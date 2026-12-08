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

// the recording is the bugs+impl agent of a real revmux round on openrouter/deepseek/deepseek-v4-flash#high,
// opencode 2.4.3, with the reviewer's paths and user name rewritten
func opencodeCapture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "opencode-clean.jsonl"))
	require.NoError(t, err)
	require.NotEmpty(t, data)
	return data
}

func opencodePatch(t *testing.T, match func(map[string]any) bool, patch func(map[string]any)) []byte {
	t.Helper()
	return opencodePatchBytes(t, opencodeCapture(t), match, patch)
}

// opencodePatchBytes patches the first event of data that match accepts.
func opencodePatchBytes(t *testing.T, data []byte, match func(map[string]any) bool, patch func(map[string]any)) []byte {
	t.Helper()
	out := &bytes.Buffer{}
	patched := false
	for line := range bytes.SplitSeq(data, []byte("\n")) {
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

// opencodeNarrated is the recording with a line of narration holding an object added to its first tool
// step, the shape a model that comments between tool calls produces.
func opencodeNarrated(t *testing.T) []byte {
	t.Helper()
	data := opencodeCapture(t)
	at := bytes.Index(data, []byte(`{"type":"tool_use"`))
	require.Positive(t, at)
	end := at + bytes.IndexByte(data[at:], '\n') + 1
	line := `{"type":"text","part":{"type":"text","text":"Checking whether map[string]any{} is ever nil here."}}` + "\n"
	return append(append(append([]byte{}, data[:end]...), line...), data[end:]...)
}

// opencodeStop is a step_finish ending the run, the only one that makes a held object the answer.
const opencodeStop = `{"type":"step_finish","part":{"type":"step-finish","reason":"stop"}}` + "\n"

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
	assert.Equal(t, []string{"run", "--standalone", "--format", "json", "--archived", "--thinking", "--agent", "build",
		"--model", "openrouter/deepseek/deepseek-v4-flash#high"}, call.Args, "the effort is the model's variant")
	assert.NotContains(t, call.Args, "review this", "the prompt goes in on stdin, never on argv")
}

func TestOpencode_args_optionalFlagsOmitted(t *testing.T) {
	runner := fakeRunner("emit", writeFixture(t, opencodeCapture(t)))
	_, err := executor.NewOpencode(runner, executor.Opts{}).Run(context.Background(), executor.Request{Prompt: "x"}, discardSink())
	require.NoError(t, err)
	assert.Equal(t, []string{"run", "--standalone", "--format", "json", "--archived", "--thinking", "--agent", "build"},
		runner.CommandCalls()[0].Args, "the build agent is pinned, or a global default_agent escapes its permissions")
}

func TestOpencode_Run_effortWithoutModel(t *testing.T) {
	runner := fakeRunner("emit", writeFixture(t, opencodeCapture(t)))
	sink, events := collectSink()
	_, err := executor.NewOpencode(runner, executor.Opts{}).Run(context.Background(),
		executor.Request{Prompt: "x", Effort: "high"}, sink)
	require.NoError(t, err)
	assert.NotContains(t, strings.Join(runner.CommandCalls()[0].Args, " "), "high")
	assert.Equal(t, []string{"effort high not applied: no model to carry the variant"}, eventsOf(events(), executor.EventInfo),
		"an effort that cannot reach the model is said, not dropped silently")
}

// a model naming its own #variant keeps it, since a second one on the same model fails the run
func TestOpencode_Run_nativeVariant(t *testing.T) {
	runner := fakeRunner("emit", writeFixture(t, opencodeCapture(t)))
	sink, events := collectSink()
	_, err := executor.NewOpencode(runner, executor.Opts{}).Run(context.Background(),
		executor.Request{Prompt: "x", Model: "openai/gpt-6-astra#xhigh", Effort: "high"}, sink)
	require.NoError(t, err)
	args := runner.CommandCalls()[0].Args
	assert.Equal(t, []string{"--model", "openai/gpt-6-astra#xhigh"}, args[len(args)-2:])
	assert.Equal(t, []string{"effort high not applied: the model names its own #variant"},
		eventsOf(events(), executor.EventInfo))
}

func TestOpencode_Run_projectConfigEnabled(t *testing.T) {
	// an inherited 1 in either switch must not keep the config off while the operator turned it on
	t.Setenv("OPENCODE_CONFIG_PROJECT_DISABLE", "1")
	t.Setenv("OPENCODE_DISABLE_PROJECT_CONFIG", "1")
	sink, events := collectSink()
	res, err := executor.NewOpencode(fakeRunner("env", "-"), executor.Opts{OpencodeProjectConfig: true}).
		Run(context.Background(), executor.Request{Prompt: "x"}, sink)
	require.NoError(t, err)

	env := map[string]string{}
	for line := range strings.SplitSeq(res.Raw, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	assert.Equal(t, "0", env["OPENCODE_CONFIG_PROJECT_DISABLE"])
	assert.Equal(t, "0", env["OPENCODE_DISABLE_PROJECT_CONFIG"])
	assert.NotEmpty(t, env["OPENCODE_CONFIG_CONTENT"], "the closed tool set still travels with the run")
	assert.Contains(t, eventsOf(events(), executor.EventInfo),
		"project config enabled: the reviewed repository's opencode config, plugins and MCP servers load",
		"a run outside the boundary says so")
}

func TestOpencode_Run_env(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	// an inherited 0 in either switch must not turn the reviewed repo's config back on: opencode reads the
	// first and falls back to the second
	t.Setenv("OPENCODE_CONFIG_PROJECT_DISABLE", "0")
	t.Setenv("OPENCODE_DISABLE_PROJECT_CONFIG", "0")
	t.Setenv("OPENCODE_CONFIG", filepath.Join("conf", "opencode.json"))
	t.Setenv("OPENCODE_CONFIG_DIR", "conf")
	launch, err := os.Getwd()
	require.NoError(t, err)

	res, err := executor.NewOpencode(fakeRunner("env", "-"), executor.Opts{WorkDir: t.TempDir()}).Run(context.Background(),
		executor.Request{Prompt: "x"}, discardSink())
	require.NoError(t, err)

	env := map[string]string{}
	for line := range strings.SplitSeq(res.Raw, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	assert.Equal(t, "1", env["OPENCODE_CONFIG_PROJECT_DISABLE"], "the reviewed repo's opencode config never loads")
	assert.Equal(t, "1", env["OPENCODE_DISABLE_PROJECT_CONFIG"])
	assert.Equal(t, filepath.Join(launch, "conf", "opencode.json"), env["OPENCODE_CONFIG"],
		"a relative config file resolves where revmux started, never in the reviewed checkout")
	assert.Equal(t, filepath.Join(launch, "conf"), env["OPENCODE_CONFIG_DIR"])
	assert.NotContains(t, res.Raw, "CLAUDECODE=", "the shared scrub still applies")

	require.NotEmpty(t, env["OPENCODE_CONFIG_CONTENT"], "the permissions travel in the environment")
	var got struct {
		Share      string          `json:"share"`
		Permission json.RawMessage `json:"permission"`
		Agent      struct {
			Build struct {
				Permission json.RawMessage `json:"permission"`
			} `json:"build"`
		} `json:"agent"`
	}
	require.NoError(t, json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &got))
	assert.Equal(t, "disabled", got.Share)
	assert.JSONEq(t, string(got.Permission), string(got.Agent.Build.Permission),
		"repeated on the build agent, or a global agent rule applied after the top-level ones reopens the set")

	// the order is the point: the last matching rule wins, so the closing "*" must come first
	dec := json.NewDecoder(bytes.NewReader(got.Permission))
	_, err = dec.Token()
	require.NoError(t, err)
	first, err := dec.Token()
	require.NoError(t, err)
	assert.Equal(t, "*", first, "everything is denied before anything is allowed")

	var perm map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(got.Permission, &perm))
	assert.JSONEq(t, `"deny"`, string(perm["*"]))
	for _, tool := range []string{"grep", "glob", "shell", "webfetch", "websearch", "external_directory"} {
		assert.JSONEq(t, `"allow"`, string(perm[tool]), tool)
	}
	assert.JSONEq(t, `{"*":"allow","*.env":"ask","*.env.*":"ask","*.env.example":"allow"}`, string(perm["read"]),
		"read keeps opencode's own .env rules")
	assert.Len(t, perm, 8, "nothing outside the reading tools is allowed")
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
	// every step of the recording wrote nothing to the cache, so one is given a write or the sum below
	// would pass with that counter left out
	data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "step_finish" }, func(ev map[string]any) {
		ev["part"].(map[string]any)["tokens"].(map[string]any)["cache"].(map[string]any)["write"] = 1000
	})
	res, events := opencodeRun(t, data, req, executor.Opts{})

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
	assert.Equal(t, 88843+1000, res.Tokens, "every counter of every step: input, output, reasoning and both caches")

	activity := eventsOf(events, executor.EventActivity)
	require.NotEmpty(t, activity)
	assert.Equal(t, "Let me start by reading the scope document to understand what is under review.", activity[0])
	assert.Contains(t, activity, "The diff adds a single function `first` to `main.go`. There is no stated goal for the "+
		"change (`none provided`), so I calibrate against what the code does, not what it should do.",
		"the sentence ahead of the fenced answer is kept")
	for _, line := range activity {
		assert.NotContains(t, line, `"findings"`, "the answer is not a log line")
		assert.NotContains(t, line, "```")
	}

	progress := eventsOf(events, executor.EventProgress)
	assert.Contains(t, progress, "shell git diff")
	assert.Contains(t, progress, "read repo/main.go", "a path is shortened like claude's")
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
	// the shape of a captured refusal of an unknown variant, which ends the run with exit 1 and no answer
	data := []byte(`{"type":"error","timestamp":1796041795996,"sessionID":"ses_x","error":{"type":"provider.no-route",` +
		`"message":"Variant unavailable for openrouter/deepseek/deepseek-v4-flash: low"}}` + "\n")
	res, events := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
	assert.Equal(t, []string{"opencode error: Variant unavailable for openrouter/deepseek/deepseek-v4-flash: low"},
		eventsOf(events, executor.EventInfo))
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
		return texts == 1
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
	activity := eventsOf(events, executor.EventActivity)
	require.NotEmpty(t, activity)
	assert.True(t, strings.HasPrefix(activity[len(activity)-1], "The guard returns struct{}{} when empty. The diff adds"),
		"the lead-in, brace and all, is narration and is kept")
}

func TestOpencode_Run_earlierStepObjectNotKept(t *testing.T) {
	// narration in an earlier step decodes as an object; a stall before the final answer must still read
	// as unanswered, or the retry is skipped
	data := opencodeNarrated(t)
	data = data[:bytes.LastIndex(data, []byte(`{"type":"text"`))]
	require.Contains(t, string(data), "is ever nil here.")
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
		return texts == 1
	}, func(ev map[string]any) {
		ev["part"].(map[string]any)["text"] = "The guard returns struct{}{} when empty.\n\n```json\n{\"findings\": [{\"file\": \"main.go\""
	})
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_errorAfterToolStepClearsObject(t *testing.T) {
	// narration in a tool-calling step decodes as an object, and the next request fails before a new step
	// starts; the run is unanswered
	data := opencodeNarrated(t)
	text := bytes.Index(data, []byte("is ever nil here."))
	next := bytes.Index(data[text:], []byte(`{"type":"step_start"`))
	require.Positive(t, next)
	data = append(data[:text+next:text+next],
		[]byte(`{"type":"error","error":{"type":"provider.error","message":"rate limited"}}`+"\n")...)
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_answerSelection(t *testing.T) {
	const answer = `{"findings":[{"file":"a.go"}]}`
	const other = `{"findings":[{"file":"b.go"}]}`
	tests := []struct {
		name  string
		parts []string // text parts of the final step, in order
		want  string   // empty means no answer
	}{
		{name: "bare answer", parts: []string{answer}, want: answer},
		{name: "fenced answer", parts: []string{"```json\n" + answer + "\n```"}, want: answer},
		{name: "prose {} before answer", parts: []string{"map[string]any{} is nil.\n" + answer}, want: answer},
		{name: "prose object before answer", parts: []string{`e.g. {"x":1} then` + "\n" + answer}, want: answer},
		{name: "empty sample of the shape after the answer",
			parts: []string{answer + "\n\nWith nothing to report it would be {\"findings\":[]} instead."}, want: answer},
		{name: "snippet of another shape after the answer",
			parts: []string{"```json\n" + answer + "\n```\n\nThe config sets\n" + `{"edit":"deny"}`}, want: answer},
		{name: "later part with no candidate keeps the answer", parts: []string{answer, "That is all."}, want: answer},
		{name: "same answer twice", parts: []string{answer, "```json\n" + answer + "\n```"}, want: answer},
		{name: "same answer twice, reformatted",
			parts: []string{answer, "```json\n{\n  \"findings\": [ {\"file\": \"a.go\"} ]\n}\n```"}, want: answer},
		{name: "two answers it cannot tell apart", parts: []string{answer, other}},
		{name: "only an inline sample", parts: []string{`It would be {"findings":[]} here.`}, want: `{"findings":[]}`},
		{name: "only other shapes", parts: []string{"{} and " + `{"edit":"deny"}`}},
		{name: "truncated answer after prose {}", parts: []string{`see {} here {"findings":[`}},
		{name: "no object", parts: []string{"nothing to report"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var data []byte
			for _, p := range tt.parts {
				line, err := json.Marshal(map[string]any{"type": "text", "part": map[string]any{"type": "text", "text": p}})
				require.NoError(t, err)
				data = append(append(data, line...), '\n')
			}
			data = append(data, opencodeStop...)
			res, _ := opencodeRun(t, data, executor.Request{Prompt: "x", Schema: finding.FinderSchema()}, executor.Opts{})
			if tt.want == "" {
				assert.Empty(t, res.StructuredOutput)
				return
			}
			assert.JSONEq(t, tt.want, string(res.StructuredOutput))
		})
	}
}

func TestOpencode_Run_lengthFinish(t *testing.T) {
	answerStep := func(text, reason string) string {
		line, _ := json.Marshal(map[string]any{"type": "text", "part": map[string]any{"type": "text", "text": text}})
		return `{"type":"step_start","part":{"type":"step-start"}}` + "\n" + string(line) + "\n" +
			`{"type":"step_finish","part":{"type":"step-finish","reason":"` + reason + `"}}` + "\n"
	}
	const rest = "```json\n{\"findings\":[{\"file\":\"b.go\"}]}\n```"
	tests := []struct {
		name     string
		stream   string
		answered bool
	}{
		{name: "a decoded answer cut by length, then the rest in a new step",
			stream: answerStep(`{"findings":[{"file":"a.go"}]}`, "length") + answerStep(rest, "stop")},
		{name: "a cut JSON prefix counts as answer text",
			stream: answerStep("```json\n{\"findings\":[{\"file\":\"a.go\"", "length") + answerStep(rest, "stop")},
		{name: "a third step does not clear it",
			stream: answerStep(`{"findings":[`, "length") + answerStep("Continuing.", "tool-calls") + answerStep(rest, "stop")},
		{name: "a length that cut only narration leaves the answer clean",
			stream: answerStep("Checking the guard first.", "length") + answerStep(rest, "stop"), answered: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, _ := opencodeRun(t, []byte(tt.stream), executor.Request{Prompt: "x", Schema: finding.FinderSchema()}, executor.Opts{})
			if !tt.answered {
				assert.Empty(t, res.StructuredOutput, "the stop after a cut answer holds at best its remainder")
				return
			}
			assert.JSONEq(t, `{"findings":[{"file":"b.go"}]}`, string(res.StructuredOutput))
		})
	}

	t.Run("a length that cut a tool call leaves the answer clean", func(t *testing.T) {
		data := opencodePatch(t, func(ev map[string]any) bool {
			return ev["type"] == "step_finish" && ev["part"].(map[string]any)["reason"] == "tool-calls"
		}, func(ev map[string]any) { ev["part"].(map[string]any)["reason"] = "length" })
		res, _ := opencodeRun(t, data, executor.Request{Prompt: "x", Schema: finding.FinderSchema()}, executor.Opts{})
		assert.NotEmpty(t, res.StructuredOutput)
	})
}

func TestOpencode_Run_stepWithoutFinishDropsItsObject(t *testing.T) {
	// a step that holds an answer and fails without a step_finish leaves nothing for the next one to inherit
	stream := `{"type":"step_start","part":{"type":"step-start"}}` + "\n" +
		`{"type":"text","part":{"type":"text","text":"{\"findings\":[]}"}}` + "\n" +
		`{"type":"step_start","part":{"type":"step-start"}}` + "\n" +
		`{"type":"text","part":{"type":"text","text":"Nothing more."}}` + "\n" + opencodeStop
	res, _ := opencodeRun(t, []byte(stream), executor.Request{Prompt: "x", Schema: finding.FinderSchema()}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_errorDropsTheStepsCandidates(t *testing.T) {
	// a failed request's earlier text is not the answer, even when a stop finishes that step
	stream := `{"type":"step_start","part":{"type":"step-start"}}` + "\n" +
		`{"type":"text","part":{"type":"text","text":"{\"findings\":[]}"}}` + "\n" +
		`{"type":"error","error":{"type":"provider","message":"boom"}}` + "\n" +
		`{"type":"step_finish","part":{"type":"step-finish","reason":"stop"}}` + "\n"
	res, _ := opencodeRun(t, []byte(stream), executor.Request{Prompt: "x", Schema: finding.FinderSchema()}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_synthesisAnswerWithFindingsOnly(t *testing.T) {
	// the stage accepts an answer omitting its empty open_questions and pre_existing, so the executor must too
	stream := `{"type":"text","part":{"type":"text","text":"{\"findings\":[]}"}}` + "\n" + opencodeStop
	res, _ := opencodeRun(t, []byte(stream), executor.Request{Prompt: "x", Schema: finding.SynthesisSchema()}, executor.Opts{})
	assert.JSONEq(t, `{"findings":[]}`, string(res.StructuredOutput))
}

func TestOpencode_Run_retry(t *testing.T) {
	// the shape opencode 2.4.3's JSON writer gives a scheduled provider retry, read from its source rather
	// than captured: no live run here hit a provider backoff
	stream := `{"type":"retry","timestamp":1796041800000,"sessionID":"ses_x","messageID":"msg_x","attempt":2,` +
		`"nextRetryAt":1796041830000,"error":{"type":"provider.rate-limit","message":"Rate limit exceeded"}}` + "\n"
	_, events := opencodeRun(t, []byte(stream), executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Equal(t, []string{"retrying (attempt 2) in 30s: Rate limit exceeded"}, eventsOf(events, executor.EventInfo))
}

func TestOpencode_Run_objectHeldUntilStop(t *testing.T) {
	// narration holding `{}` is not the answer until its step finishes with stop, so a run ending any other
	// way mid-step reads as unanswered and is retried
	narration := []byte("is ever nil here.")
	tests := []struct {
		name string
		data func(t *testing.T) []byte
	}{
		{name: "stall after narration, before the step finishes", data: func(t *testing.T) []byte {
			data := opencodeNarrated(t)
			at := bytes.Index(data, narration)
			return data[:at+bytes.IndexByte(data[at:], '\n')+1]
		}},
		{name: "exit after a tool-calls finish, before the next step", data: func(t *testing.T) []byte {
			data := opencodeNarrated(t)
			at := bytes.Index(data, narration)
			next := bytes.Index(data[at:], []byte(`{"type":"step_start"`))
			require.Positive(t, next)
			return data[:at+next]
		}},
		{name: "final step cut off at max tokens after prose holding {}", data: func(t *testing.T) []byte {
			data := opencodePatch(t, func(ev map[string]any) bool { return ev["type"] == "text" }, func(ev map[string]any) {
				ev["part"].(map[string]any)["text"] = "Checking whether map[string]any{} is ever nil here, then"
			})
			require.Contains(t, string(data), `"reason":"stop"`)
			return bytes.Replace(data, []byte(`"reason":"stop"`), []byte(`"reason":"length"`), 1)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := tt.data(t)
			require.Contains(t, string(data), "is ever nil here")
			res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
			assert.Empty(t, res.StructuredOutput)
		})
	}
}

func TestOpencode_Run_toolUseDropsHeldObject(t *testing.T) {
	// a provider reporting stop on a tool-calling step must not turn the narration before the call into
	// the answer
	data := opencodeCapture(t)
	at := bytes.Index(data, []byte(`{"type":"tool_use"`))
	require.Positive(t, at)
	narration := `{"type":"text","part":{"type":"text","text":"Checking whether map[string]any{} is ever nil here."}}` + "\n"
	data = append(append(append([]byte{}, data[:at]...), narration...), data[at:]...)
	end := bytes.Index(data, []byte(`{"type":"step_finish"`))
	require.Positive(t, end)
	data = append(append([]byte{}, data[:end]...), opencodeStop...)
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}

func TestOpencode_Run_eventAfterAnswerDropsIt(t *testing.T) {
	// a step starting after the answering one means the run went on and stalled before answering again,
	// and an error after it means the run failed; neither is answered
	for _, tail := range []string{
		`{"type":"step_start","part":{"type":"step-start"}}`,
		`{"type":"error","error":{"type":"provider.error","message":"rate limited"}}`,
	} {
		data := append(opencodeCapture(t), tail+"\n"...)
		res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
		assert.Empty(t, res.StructuredOutput, tail)
	}
}

func TestOpencode_Run_earlierStepObjectNotCarriedToStop(t *testing.T) {
	// narration after the last tool call decodes as an object, and the final step, which calls no tool,
	// finishes with stop holding no object of its own; the earlier step's object is not its answer
	data := opencodeCapture(t)
	at := bytes.LastIndex(data, []byte(`{"type":"tool_use"`))
	require.Positive(t, at)
	at += bytes.IndexByte(data[at:], '\n') + 1
	data = append(append(append([]byte{}, data[:at]...),
		`{"type":"text","part":{"type":"text","text":"Checking whether map[string]any{} is ever nil here."}}`+"\n"...), data[at:]...)
	data = opencodePatchBytes(t, data, func(ev map[string]any) bool {
		return ev["type"] == "text" && strings.Contains(ev["part"].(map[string]any)["text"].(string), "findings")
	}, func(ev map[string]any) { ev["part"].(map[string]any)["text"] = "Nothing to report." })
	res, _ := opencodeRun(t, data, executor.Request{Prompt: "x"}, executor.Opts{})
	assert.Empty(t, res.StructuredOutput)
}
