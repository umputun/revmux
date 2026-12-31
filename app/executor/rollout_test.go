package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordSink is a hand-written EventSink rather than the moq one, and that is forced rather than
// chosen: these tests exercise unexported functions so they must live in package executor, while the
// generated mock lives in a package that imports executor — using it here would be an import cycle.
type recordSink struct {
	mu     sync.Mutex
	events []Event
}

func (r *recordSink) Emit(ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *recordSink) all() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

func TestCodexStderr_sessionID(t *testing.T) {
	s := &codexStderr{}
	tests := []struct {
		name, line, want string
	}{
		{"the banner line", "session id: 019fa071-5114-7573-911c-f6f7b82b3473", "019fa071-5114-7573-911c-f6f7b82b3473"},
		{"case and spacing vary", "  Session ID:   019fa071-5114-7573-911c-f6f7b82b3473  ", "019fa071-5114-7573-911c-f6f7b82b3473"},
		{"embedded in a longer line", "codex v1 session id: 019fa071-5114-7573-911c-f6f7b82b3473 ready", "019fa071-5114-7573-911c-f6f7b82b3473"},
		{"a header line is not one", "model: gpt-5.6-sol", ""},
		{"prose mentioning a session is not one", "the session id is printed somewhere", ""},
		{"a truncated uuid is not one", "session id: 019fa071-5114", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, s.sessionID(tt.line))
		})
	}
}

func TestRolloutLog_events(t *testing.T) {
	c := NewCodex(nil, Opts{})
	tests := []struct {
		name, line string
		wantKind   EventKind
		wantText   string
	}{
		{
			// the shape codex actually writes, taken from a real rollout
			name:     "a reasoning headline is activity",
			line:     `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**Planning scoped diff inspection**"}]}}`,
			wantKind: EventActivity, wantText: "Planning scoped diff inspection",
		},
		{
			name:     "only the headline, never the paragraph behind it",
			line:     `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**Title**\nthen a whole paragraph that would flood the log"}]}}`,
			wantKind: EventActivity, wantText: "Title",
		},
		{
			// "exec_command" alone says only that codex called a tool, the same nothing a bare "Read"
			// said on the claude side. The command is in the payload, so it is what gets shown.
			name: "a function call reports the command it ran, not the tool's name",
			line: `{"type":"response_item","payload":{"type":"function_call","name":"exec_command",` +
				`"arguments":"{\"cmd\":\"cat app/executor/*.go\",\"workdir\":\"/repo\"}"}}`,
			wantKind: EventProgress, wantText: "cat app/executor/*.go",
		},
		{
			// this one's input is a JavaScript snippet rather than JSON, so the command is matched out
			name: "a custom tool call digs the command out of its snippet",
			line: `{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec",` +
				`"input":"const r = await Promise.all([\n  tools.exec_command({cmd:\"nl -ba app/executor/rollout.go\",workdir:\"/repo\"})"}}`,
			wantKind: EventProgress, wantText: "nl -ba app/executor/rollout.go",
		},
		{
			name:     "a tool call carrying no command falls back to its name",
			line:     `{"type":"response_item","payload":{"type":"function_call","name":"apply_patch"}}`,
			wantKind: EventProgress, wantText: "apply_patch",
		},
		{
			name: "a commentary message is activity",
			line: `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary",` +
				`"content":[{"type":"output_text","text":"I found a gap in the size check.\nTracing how mail is handled."}]}}`,
			wantKind: EventActivity, wantText: "I found a gap in the size check. Tracing how mail is handled.",
		},
		{
			name: "a completed command is progress, without the shell that ran it",
			line: `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution",` +
				`"command":["/bin/zsh","-lc","git rev-parse HEAD\ncat goal.md"],"aggregated_output":"abc"}}}`,
			wantKind: EventProgress, wantText: "git rev-parse HEAD cat goal.md",
		},
		{
			name: "a completed command run without a shell is shown whole",
			line: `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution",` +
				`"command":["git","show","HEAD"]}}}`,
			wantKind: EventProgress, wantText: "git show HEAD",
		},
		{
			name: "an interpreter's script is shown with the interpreter",
			line: `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution",` +
				`"command":["python3","-c","print(1)"]}}}`,
			wantKind: EventProgress, wantText: "python3 -c print(1)",
		},
		{
			name: "a program whose name ends like a shell's is shown whole",
			line: `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution",` +
				`"command":["ssh","host","uptime"]}}}`,
			wantKind: EventProgress, wantText: "ssh host uptime",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, []Event{{Kind: tt.wantKind, Text: tt.wantText}}, newRolloutLog(c).events([]byte(tt.line)))
		})
	}

	t.Run("records carrying nothing to show are dropped", func(t *testing.T) {
		for _, line := range []string{
			`{"type":"session_meta","payload":{}}`,
			`{"type":"event_msg","payload":{"type":"token_count"}}`,
			`{"type":"response_item","payload":{"type":"function_call"}}`, // no name
			`{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"   "}]}}`,
			// a shell tool's name reports nothing on its own, so a call whose command cannot be
			// recovered is dropped rather than shown. The first is the shape that put a bare "exec"
			// on screen for minutes: codex composes several commands as a JS array with no cmd key.
			`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":` +
				`"const cmds = [\n  [\"index\", \"gh api 'repos/o/r/contents/a.ts' --jq '.content'\"],\n` +
				`  [\"validate\", \"rg -n 'roots' src/session.ts\"],\n];"}}`,
			`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"not json"}}`,
			`{"type":"response_item","payload":{"type":"custom_tool_call","name":"shell"}}`,
			// codex writes this alongside every response_item/reasoning; handling both reported each
			// step twice, which is the duplicate this case exists to keep out
			`{"type":"event_msg","payload":{"type":"agent_reasoning","text":"**Planning**"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer",` +
				`"content":[{"type":"output_text","text":"{\"findings\":[]}"}]}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"review"}]}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","phase":"commentary","content":[{"text":"review"}]}}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"text":" \n "}]}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"Text","text":"hi"}]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution"}}}`,
			`not json at all`,
			``,
		} {
			assert.Empty(t, newRolloutLog(c).events([]byte(line)), "line %q", line)
		}
	})

	t.Run("a batch reports every command it carries, in order", func(t *testing.T) {
		evs := newRolloutLog(c).events([]byte(`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":` +
			`"await Promise.all([tools.exec_command({cmd:\"cat scope.md\"}), tools.exec_command({cmd:\"git diff\"})])"}}`))
		assert.Equal(t, []Event{{Kind: EventProgress, Text: "cat scope.md"}, {Kind: EventProgress, Text: "git diff"}}, evs)
	})
}

func TestRolloutLog_events_commandOnce(t *testing.T) {
	call := func(input string) string {
		data, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{
			"type": "custom_tool_call", "name": "exec", "input": input}})
		require.NoError(t, err)
		return string(data)
	}
	const output = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1"}}`
	ran := func(cmd string) string {
		data, err := json.Marshal(map[string]any{"type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "item": map[string]any{"type": "CommandExecution", "command": []string{"/bin/zsh", "-lc", cmd}}}})
		require.NoError(t, err)
		return string(data)
	}

	tests := []struct {
		name  string
		lines []string
		want  []string
	}{
		{"a command read from its call is not reported again when it completes",
			[]string{call(`tools.exec_command({cmd:"cat scope.md"})`), ran("cat scope.md")}, []string{"cat scope.md"}},
		{"escapes in the snippet do not hide that it is the same command",
			[]string{call(`tools.exec_command({cmd:"rg \"a|b\" .\ngit status"})`), ran("rg \"a|b\" .\ngit status")},
			[]string{`rg "a|b" . git status`}},
		{"a command the snippet does not spell out is reported when it completes",
			[]string{call("await eval(load(\"sh\"))(`git diff`)"), ran("git diff")}, []string{"git diff"}},
		{"the same command run again is reported again",
			[]string{call(`tools.exec_command({cmd:"git status"})`), ran("git status"), ran("git status")},
			[]string{"git status", "git status"}},
		{"a command the snippet builds from parts is reported once, whole",
			[]string{call(`tools.exec_command({cmd:"git diff " + sha})`), ran("git diff abc123"), output,
				call("load(\"sh\")(`git diff`)"), ran("git diff")},
			[]string{"git diff abc123", "git diff"}},
		{"a command its call never ran does not hide a later one",
			[]string{call(`if (x) tools.exec_command({cmd:"git diff"})`), output, call("load(\"sh\")(`git diff`)"), ran("git diff")},
			[]string{"git diff", "git diff"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := newRolloutLog(NewCodex(nil, Opts{}))
			var got []string
			for _, line := range tc.lines {
				for _, ev := range l.events([]byte(line)) {
					got = append(got, ev.Text)
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRolloutLog_read(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	c := NewCodex(nil, Opts{})

	write := func(t *testing.T, lines string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // path from t.TempDir
		require.NoError(t, err)
		_, err = f.WriteString(lines)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}

	sink := &recordSink{}
	write(t, `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**First step**"}]}}`+"\n")
	l := newRolloutLog(c)
	l.read(path, sink)
	offset := l.offset
	require.Positive(t, offset)
	require.Len(t, sink.all(), 1)
	assert.Equal(t, "First step", sink.all()[0].Text)

	t.Run("a second pass reports only what was appended since", func(t *testing.T) {
		write(t, `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**Second step**"}]}}`+"\n")
		l.read(path, sink)
		assert.Greater(t, l.offset, offset)
		require.Len(t, sink.all(), 2, "the first record must not be replayed")
		assert.Equal(t, "Second step", sink.all()[1].Text)
	})

	t.Run("a missing file is not a failure, it is just quiet", func(t *testing.T) {
		absent := newRolloutLog(c)
		absent.offset = 7
		absent.read(filepath.Join(dir, "absent.jsonl"), &recordSink{})
		assert.Equal(t, int64(7), absent.offset)
	})
}

// codex prints the session id before it creates the rollout, so the file is not there for the first
// glob. Giving up at that one look silenced a real codex source for a whole review while its rollout
// filled beside it, which is why the tail keeps looking rather than returning.
func TestCodex_tailRollout(t *testing.T) {
	t.Run("an unknown session reports nothing and stops when the run does", func(t *testing.T) {
		c := NewCodex(nil, Opts{})
		sink := &recordSink{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.tailRollout(ctx, "no-such-session-id", sink, nil)
		}()
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("the tail must end with the run rather than outlive it")
		}
		assert.Empty(t, sink.all(), "a session with no rollout reports nothing at all")
	})

	t.Run("a rollout created after the tail starts is still picked up, from its first record", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CODEX_HOME", home)
		id := "019fa762-cebb-7703-a1f6-c1d1832b3bef"
		dir := filepath.Join(home, "sessions", "2026", "07", "28")
		require.NoError(t, os.MkdirAll(dir, 0o750))

		c := NewCodex(nil, Opts{})
		require.Empty(t, c.rolloutPath(id), "the file must be absent when the tail starts, or this proves nothing")

		sink := &recordSink{}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.tailRollout(ctx, id, sink, nil)
		}()

		// **this is the assertion that catches a tail giving up at its first look, and it has to come
		// before the file is written.** Asserting only that the records arrive races the goroutine's
		// first glob against this test's own write: a tail that returns immediately still passes
		// whenever the write wins, which is most of the time. Waiting on the tail NOT returning is the
		// half that cannot be won by luck — a single-glob tail is finished within microseconds here.
		select {
		case <-done:
			t.Fatal("the tail gave up at its first look instead of waiting for a file codex had not created yet")
		case <-time.After(2 * rolloutPollInterval):
		}

		body := `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**First**"}]}}` + "\n" +
			`{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**Second**"}]}}` + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "rollout-2026-07-28T01-21-38-"+id+".jsonl"), []byte(body), 0o600))

		require.Eventually(t, func() bool { return len(sink.all()) == 2 }, 5*time.Second, 20*time.Millisecond,
			"both records must be reported, and from offset zero rather than from wherever the file was found")
		cancel()
		<-done
		assert.Equal(t, "First", sink.all()[0].Text, "the record written before the file was found is not skipped")
		assert.Equal(t, "Second", sink.all()[1].Text)
	})

	t.Run("an empty id never globs", func(t *testing.T) {
		c := NewCodex(nil, Opts{})
		assert.Empty(t, c.rolloutPath(""))
	})
}

func TestRolloutLog_read_partialTrailingLine(t *testing.T) {
	// the record codex is midway through writing. Counting it would advance the offset past bytes
	// that do not exist yet, so the completed record is skipped when it finally lands - and the half
	// of it that was read fails to parse and is lost. Both halves of that bug are what this pins.
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	c := NewCodex(nil, Opts{})

	whole := `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"**Done**"}]}}` + "\n"
	half := `{"type":"response_item","payload":{"type":"reason`
	require.NoError(t, os.WriteFile(path, []byte(whole+half), 0o600))

	sink := &recordSink{}
	l := newRolloutLog(c)
	l.read(path, sink)
	require.Len(t, sink.all(), 1, "only the complete record is reported")
	assert.Equal(t, "Done", sink.all()[0].Text)
	assert.Equal(t, int64(len(whole)), l.offset, "the offset stops at the last newline, not past the partial line")

	t.Run("the rest of that record is reported once it lands", func(t *testing.T) {
		rest := `ing","summary":[{"text":"**Finished**"}]}}` + "\n"
		require.NoError(t, os.WriteFile(path, []byte(whole+half+rest), 0o600))

		l.read(path, sink)
		require.Len(t, sink.all(), 2, "the record completed since the last pass must not be skipped")
		assert.Equal(t, "Finished", sink.all()[1].Text)
		assert.Equal(t, int64(len(whole+half+rest)), l.offset)
	})
}

func TestCodex_codexHome(t *testing.T) {
	c := NewCodex(nil, Opts{})

	t.Run("CODEX_HOME wins when set", func(t *testing.T) {
		t.Setenv("CODEX_HOME", "/somewhere/else")
		assert.Equal(t, "/somewhere/else", c.codexHome())
		assert.Empty(t, c.rolloutPath("019fa071-5114-7573-911c-f6f7b82b3473"),
			"and the glob follows it, finding nothing there rather than falling back to the default")
	})

	t.Run("the default otherwise", func(t *testing.T) {
		t.Setenv("CODEX_HOME", "")
		home, err := os.UserHomeDir()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(home, ".codex"), c.codexHome())
	})
}

func TestCodex_rolloutCmds_quotedKey(t *testing.T) {
	// a pattern expecting an unquoted cmd key missed every command codex wrote as {"cmd":"..."}
	c := NewCodex(nil, Opts{})

	tests := []struct {
		name, input string
		want        []string
	}{
		{"quoted key, as a custom_tool_call actually writes it",
			`const r = await tools.exec_command({"cmd":"sed -n '1,240p' scope.md","workdir":"/repo"})`,
			[]string{`sed -n '1,240p' scope.md`}},
		{"unquoted key still works", `exec_command(cmd: "go test ./...")`, []string{"go test ./..."}},
		{"escaped quotes inside the command survive",
			`{"cmd":"rg -n \"foo|bar\" ."}`, []string{`rg -n "foo|bar" .`}},
		{"a key merely ending in cmd is not the cmd key", `{"subcmd":"nope"}`, nil},
		{"no command at all", `{"workdir":"/repo"}`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, c.rolloutCmds(rolloutPayload{Input: tc.input}))
		})
	}
}

func TestCodex_tailRollout_touchesOnlyOnAdvance(t *testing.T) {
	// the guard's other direction, and the one that matters most: a poll finding no new bytes must
	// touch nothing. Every existing test asserts the timer IS reset, so a tail that touched on every
	// poll would pass them all — and a watchdog fed by its own polling never fires at all, which is
	// the failure that cannot be seen from outside.
	tests := []struct {
		name    string
		content string
		want    int32
	}{
		{"an empty rollout has not advanced, so nothing is touched", "", 0},
		{"a record advances the file and is life", `{"type":"response_item","payload":` +
			`{"type":"reasoning","summary":[{"text":"**Reading proc.go**"}]}}` + "\n", 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("CODEX_HOME", dir)
			sessions := filepath.Join(dir, "sessions", "2026", "07", "26")
			require.NoError(t, os.MkdirAll(sessions, 0o750))
			const id = "019fa0ca-0000-1111-2222-333344445555"
			require.NoError(t, os.WriteFile(filepath.Join(sessions, "rollout-2026-07-26T20-00-00-"+id+".jsonl"),
				[]byte(tc.content), 0o600))

			var touches atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			c := NewCodex(nil, Opts{})

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.tailRollout(ctx, id, &recordSink{}, func() { touches.Add(1) })
			}()

			// cancel as soon as the first pass has been made, so the count is the first pass's alone and
			// the case does not depend on how many poll intervals elapse
			cancel()
			<-done
			assert.Equal(t, tc.want, touches.Load())
		})
	}
}

func TestCodex_commandRefused(t *testing.T) {
	const id = "01a2674e-0000-1111-2222-333344445555"
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions", "2026", "12", "11")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	path := filepath.Join(dir, "rollout-2026-12-11T16-52-13-"+id+".jsonl")
	c := NewCodex(nil, Opts{})

	fixture := func(name string) string {
		data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed testdata name
		require.NoError(t, err)
		return string(data)
	}

	tests := []struct {
		name, rollout string
		want          bool
	}{
		{"result objects", fixture("codex-rollout-refused.jsonl"), true},
		{"a batch wrapped by Promise.allSettled", fixture("codex-rollout-refused-batch.jsonl"), true},
		{"plain text in a direct call's output", `{"type":"response_item","payload":{"type":"function_call_output",` +
			`"output":"sandbox-exec: sandbox_apply: Operation not permitted\n"}}`, true},
		{"an ordinary nonzero exit", `{"type":"response_item","payload":{"type":"custom_tool_call_output",` +
			`"output":[{"type":"input_text","text":"{\"exit_code\":1,\"output\":\"\"}"}]}}`, false},
		{"the agent quoting it in prose", `{"type":"response_item","payload":{"type":"message","content":[{"type":"output_text",` +
			`"text":"sandbox-exec: sandbox_apply: Operation not permitted"}]}}`, false},
		{"a command mentioning it", `{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec",` +
			`"input":"rg 'sandbox-exec: sandbox_apply: Operation not permitted'"}}`, false},
		{"unreadable records", "not json\n" + `{"type":"response_item","payload":7}` + "\n", false},
		{"an empty rollout", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, []byte(tt.rollout), 0o600))
			assert.Equal(t, tt.want, c.commandRefused(id))
		})
	}

	t.Run("no rollout to read", func(t *testing.T) {
		assert.False(t, c.commandRefused("019fa071-5114-7573-911c-f6f7b82b3473"))
		assert.False(t, c.commandRefused(""))
	})
}
