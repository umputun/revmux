package executor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/executor"
	"github.com/umputun/revmux/app/executor/mocks"
	"github.com/umputun/revmux/app/finding"
)

// the recording is one adversarial agent of a real revmux round on openrouter/deepseek/deepseek-v4-flash,
// opencode 1.18.23, with the reviewer's paths and user name rewritten
func opencodeCapture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "opencode-clean.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, data)
	return data
}

func opencodePatch(t *testing.T, match func(map[string]any) bool, patch func(map[string]any)) []byte {
	t.Helper()
	out := &bytes.Buffer{}
	patched := false
	for line := range bytes.SplitSeq(opencodeCapture(t), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev map[string]any
		require.NoError(t, json.Unmarshal(line, &ev))
		if !patched && match(ev) {
			patch(ev)
			patched = true
			line, _ = json.Marshal(ev)
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	require.True(t, patched, "no matching event in the recording")
	return out.Bytes()
}

func opencodeRun(t *testing.T, data []byte, req executor.Request, opts executor.Opts) (executor.Result, []executor.Event) {
	t.Helper()
	sink, events := collectSink()
	res, err := executor.NewOpencode(fakeRunner("emit", writeFixture(t, data)), opts).Run(context.Background(), req, sink)
	require.NoError(t, err)
	return res, events()
}

func TestOpencode_args(t *testing.T) {
	runner := fakeRunner("emit", writeFixture(t, opencodeCapture(t)))
	req := executor.Request{Prompt: "review this", Model: "openrouter/deepseek/deepseek-v4-flash", Effort: "high"}
	_, err := executor.NewOpencode(runner, executor.Opts{}).Run(context.Background(), req, discardSink())
	require.NoError(t, err)

	require.Len(t, runner.CommandCalls(), 1)
	call := runner.CommandCalls()[0]
	assert.Equal(t, "opencode", call.Name)
	assert.Equal(t, []string{"run", "--format", "json", "--pure", "--thinking",
		"--model", "openrouter/deepseek/deepseek-v4-flash", "--variant", "high"}, call.Args)
	assert.NotContains(t, call.Args, "review this", "the prompt goes in on stdin, never on argv")
}

func TestOpencode_args_optionalFlagsOmitted(t *testing.T) {
	runner := fakeRunner("emit", writeFixture(t, opencodeCapture(t)))
	_, err := executor.NewOpencode(runner, executor.Opts{}).Run(context.Background(), executor.Request{Prompt: "x"}, discardSink())
	require.NoError(t, err)
	assert.Equal(t, []string{"run", "--format", "json", "--pure", "--thinking"}, runner.CommandCalls()[0].Args)
}

func TestOpencode_Run_env(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	res, err := executor.NewOpencode(fakeRunner("env", "-"), executor.Opts{}).Run(context.Background(),
		executor.Request{Prompt: "x"}, discardSink())
	require.NoError(t, err)

	var cfg string
	for line := range strings.SplitSeq(res.Raw, "\n") {
		if v, ok := strings.CutPrefix(line, "OPENCODE_CONFIG_CONTENT="); ok {
			cfg = v
		}
	}
	require.NotEmpty(t, cfg, "the read-only permissions travel in the environment")
	var got struct {
		Permission map[string]string `json:"permission"`
	}
	require.NoError(t, json.Unmarshal([]byte(cfg), &got))
	assert.Equal(t, "deny", got.Permission["edit"])
	assert.Equal(t, "deny", got.Permission["task"], "a reviewer cannot fan out into subagents")
	for _, key := range []string{"bash", "external_directory", "doom_loop"} {
		assert.Equal(t, "allow", got.Permission[key], "%s left at ask is auto-rejected headless", key)
	}
	assert.NotContains(t, res.Raw, "CLAUDECODE=", "the shared scrub still applies")
}

func TestOpencode_Run_promptOnStdin(t *testing.T) {
	schema := finding.FinderSchema()
	res, err := executor.NewOpencode(fakeRunner("echo", ""), executor.Opts{}).Run(context.Background(),
		executor.Request{Prompt: "review this", Schema: schema}, discardSink())
	require.NoError(t, err)
	assert.Equal(t, "review this"+executor.CodexOutputContract(schema), res.Raw,
		"opencode has no --json-schema, so it gets codex's output contract")
}

func TestOpencode_Run_clean(t *testing.T) {
	req := executor.Request{Prompt: "x", Model: "openrouter/deepseek/deepseek-v4-flash", Schema: finding.FinderSchema()}
	res, events := opencodeRun(t, opencodeCapture(t), req, executor.Opts{})

	assert.Equal(t, 0, res.ExitCode)
	assert.False(t, res.IdleTimedOut)
	var out struct {
		Findings []struct {
			File   string   `json:"file"`
			Line   int      `json:"line"`
			Lenses []string `json:"lenses"`
		} `json:"findings"`
	}
	require.NoError(t, json.Unmarshal(res.StructuredOutput, &out), "the fenced answer in the last text is extracted")
	require.Len(t, out.Findings, 1)
	assert.Equal(t, "main.go", out.Findings[0].File)
	assert.Equal(t, 5, out.Findings[0].Line)
	assert.Equal(t, "openrouter/deepseek/deepseek-v4-flash", res.RequestedModel)
	assert.Empty(t, res.ActualModel, "opencode reports no model, and the request is not a confirmation of itself")
	assert.Equal(t, 13275+13519+13723+14496+14744+14945+15335, res.Tokens, "the sum of every step's total")

	activity := eventsOf(events, executor.EventActivity)
	require.NotEmpty(t, activity)
	assert.Equal(t, "Let me start by reading the scope document to understand what is under review.", activity[0])
	assert.Contains(t, activity, "Now let me check whether the existing `div` has any caller, to understand "+
		"whether there's an implied contract about panic-safety:")
	for _, line := range activity {
		assert.NotContains(t, line, `"findings"`, "the answer is not a log line")
		assert.NotContains(t, line, "```")
	}

	progress := eventsOf(events, executor.EventProgress)
	assert.Contains(t, progress, "bash git diff")
	assert.Contains(t, progress, "read repo/main.go", "a camelCase filePath is shortened like claude's")
	assert.Empty(t, eventsOf(events, executor.EventInfo))
}

func TestOpencode_Run_reasoningFirstLineOnly(t *testing.T) {
	data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "reasoning" }, func(ev map[string]any) {
		ev["part"].(map[string]any)["text"] = "\nChecking the diff first.\nThen a whole paragraph\nof reasoning."
	})
	_, events := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Equal(t, "Checking the diff first.", eventsOf(events, executor.EventActivity)[0])
}

func TestOpencode_Run_reportsIdleTimeout(t *testing.T) {
	_, events := opencodeRun(t, opencodeCapture(t), executor.Request{Prompt: "x"}, executor.Opts{IdleTimeout: 5 * time.Minute})
	require.NotEmpty(t, events)
	assert.Equal(t, executor.Event{Kind: executor.EventInfo, Text: "idle timeout: 5m0s"}, events[0])
}

func TestOpencode_Run_toolError(t *testing.T) {
	data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "tool_use" }, func(ev map[string]any) {
		st := ev["part"].(map[string]any)["state"].(map[string]any)
		st["status"], st["error"] = "error", "The user rejected permission to use this specific tool call."
	})
	_, events := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Equal(t, []string{"tool failed: read input/scope.md: The user rejected permission to use this specific tool call."},
		eventsOf(events, executor.EventInfo))
	assert.NotContains(t, eventsOf(events, executor.EventProgress), "read input/scope.md")
}

func TestOpencode_Run_errorEvent(t *testing.T) {
	// the shape of a captured 401, which ends the run with exit 1 and no answer
	data := []byte(`{"type":"error","error":{"name":"APIError","data":{"message":"This API key has expired.\nCreate a new one.","statusCode":401}}}` + "\n")
	res, events := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
	assert.Equal(t, []string{"opencode error: This API key has expired. Create a new one."}, eventsOf(events, executor.EventInfo))
}

func TestOpencode_Run_truncatedStream(t *testing.T) {
	data := opencodeCapture(t)
	at := bytes.LastIndex(data, []byte(`severity`))
	require.Positive(t, at, "the cut must land inside the answer")
	res, _ := opencodeRun(t, data[:at], executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput, "a malformed stream degrades rather than failing the run")
	assert.NotEmpty(t, res.Raw)
}

func TestOpencode_Run_idleTimeout(t *testing.T) {
	// the recording cut before its answer, from a process that then hangs
	data := opencodeCapture(t)
	data = data[:bytes.LastIndex(data, []byte(`{"type":"text"`))]

	fired := make(chan func(), 1)
	clk := &mocks.ClockMock{
		NowFunc: func() time.Time { return time.Unix(0, 0).UTC() },
		AfterFuncFunc: func(_ time.Duration, f func()) executor.Timer {
			fired <- f
			return &mocks.TimerMock{StopFunc: func() bool { return true }, ResetFunc: func(time.Duration) bool { return true }}
		},
	}
	seen := make(chan struct{})
	var once sync.Once
	sink := &mocks.EventSinkMock{EmitFunc: func(ev executor.Event) {
		if ev.Kind == executor.EventActivity {
			once.Do(func() { close(seen) })
		}
	}}
	go func() {
		expire := <-fired
		<-seen
		expire()
	}()

	o := executor.NewOpencode(fakeRunner("stall", writeFixture(t, data)), executor.Opts{IdleTimeout: time.Minute, Clock: clk})
	res, err := o.Run(context.Background(), executor.Request{Prompt: "x"}, sink)
	require.NoError(t, err, "an idle timeout is a retryable outcome, not a failure")
	assert.True(t, res.IdleTimedOut)
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_proseBraceBeforeAnswer(t *testing.T) {
	// a `{}` quoted in the lead-in decodes on its own, and must not stand in for the answer after it
	texts := 0
	data := opencodePatch(t, func(ev map[string]any) bool {
		if ev["type"] == "text" {
			texts++
		}
		return texts == 2
	}, func(ev map[string]any) {
		part := ev["part"].(map[string]any)
		part["text"] = "The guard returns struct{}{} when empty.\n\n" + part["text"].(string)
	})
	res, events := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	var out struct {
		Findings []json.RawMessage `json:"findings"`
	}
	require.NoError(t, json.Unmarshal(res.StructuredOutput, &out))
	assert.Len(t, out.Findings, 1)
	assert.Contains(t, eventsOf(events, executor.EventActivity), "The guard returns struct{}{} when empty.")
}

func TestOpencode_Run_earlierStepObjectNotKept(t *testing.T) {
	// narration in an earlier step decodes as an object; a stall before the final answer must still read
	// as unanswered, or the retry is skipped
	data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "text" }, func(ev map[string]any) {
		ev["part"].(map[string]any)["text"] = "Checking whether map[string]any{} is ever nil here."
	})
	data = data[:bytes.LastIndex(data, []byte(`{"type":"text"`))]
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_proseBraceBeforeTruncatedAnswer(t *testing.T) {
	// the answer was cut off by the model, so the `{}` in the lead-in must not stand in for it
	texts := 0
	data := opencodePatch(t, func(ev map[string]any) bool {
		if ev["type"] == "text" {
			texts++
		}
		return texts == 2
	}, func(ev map[string]any) {
		ev["part"].(map[string]any)["text"] = "The guard returns struct{}{} when empty.\n\n```json\n{\"findings\": [{\"file\": \"main.go\""
	})
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_errorAfterToolStepClearsObject(t *testing.T) {
	// narration in a tool-calling step decodes as an object, and the next request fails before a new step
	// starts; the run is unanswered
	data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "text" }, func(ev map[string]any) {
		ev["part"].(map[string]any)["text"] = "Checking whether map[string]any{} is ever nil here."
	})
	text := bytes.Index(data, []byte("is ever nil here.")) // the patched line is re-marshaled, keys sorted
	next := bytes.Index(data[text:], []byte(`{"type":"step_start"`))
	require.Positive(t, next)
	data = append(data[:text+next:text+next],
		[]byte(`{"type":"error","error":{"name":"APIError","data":{"message":"rate limited","statusCode":429}}}`+"\n")...)
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}
