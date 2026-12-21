package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/executor"
	"github.com/umputun/revmux/app/pipeline"
)

func TestRunOpts_barSupported(t *testing.T) {
	tests := []struct {
		name, program, version string
		want                   bool
	}{
		{name: "agterm at any version", program: "agterm", version: "0.45.0", want: true},
		{name: "agterm without a version", program: "agterm", want: true},
		{name: "ghostty 1.2.0", program: "ghostty", version: "1.2.0", want: true},
		{name: "ghostty tip build", program: "ghostty", version: "1.3.0-main+0a1b2c3", want: true},
		{name: "ghostty 2.0", program: "ghostty", version: "2.0", want: true},
		{name: "ghostty before 1.2", program: "ghostty", version: "1.1.3", want: false},
		{name: "ghostty without a version", program: "ghostty", want: false},
		{name: "ghostty with garbage version", program: "ghostty", version: "tip", want: false},
		{name: "iterm2", program: "iTerm.app", version: "3.6.6", want: false},
		{name: "no terminal program", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"TERM_PROGRAM": tc.program, "TERM_PROGRAM_VERSION": tc.version}
			o := runOpts{getenv: func(k string) string { return env[k] }}
			assert.Equal(t, tc.want, o.barSupported())
		})
	}

	t.Run("no getenv means no bar", func(t *testing.T) {
		assert.False(t, runOpts{}.barSupported())
	})
}

func TestTermBar_observe(t *testing.T) {
	launch := func(agents []string, skipSynthesis, skipVerify bool) pipeline.Event {
		l := &pipeline.Launch{Stages: []pipeline.LaunchPrompt{
			{Name: "synthesis", Skipped: skipSynthesis}, {Name: "verify", Skipped: skipVerify}}}
		for _, a := range agents {
			l.Agents = append(l.Agents, pipeline.LaunchAgent{Name: a})
		}
		return pipeline.Event{Kind: pipeline.EventResolved, Launch: l}
	}
	stage := func(name string) pipeline.Event { return pipeline.Event{Kind: pipeline.EventStage, Stage: name} }
	done := func(agent string) pipeline.Event { return pipeline.Event{Kind: pipeline.EventAgentDone, Agent: agent} }
	degraded := func(agent string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentDegraded, Agent: agent}
	}

	tests := []struct {
		name   string
		events []pipeline.Event
		want   []string
	}{
		{name: "full run, verify holds the share it starts at",
			events: []pipeline.Event{launch([]string{"bugs", "impl"}, false, false), stage("find"), done("bugs"),
				degraded("impl"), stage("synthesis"), done("synthesis"), stage("verify"), done("bugs"), done("internal")},
			want: []string{ansi.SetProgressBar(25), ansi.SetProgressBar(50), ansi.SetProgressBar(75)}},
		{name: "a finished agent counts once",
			events: []pipeline.Event{launch([]string{"bugs", "impl"}, true, true), stage("find"), done("bugs"),
				done("bugs"), degraded("bugs")},
			want: []string{ansi.SetProgressBar(50)}},
		{name: "skipped stages are no work",
			events: []pipeline.Event{launch([]string{"bugs", "impl"}, true, true), stage("find"), done("bugs"),
				done("impl")},
			want: []string{ansi.SetProgressBar(50), ansi.SetProgressBar(100)}},
		{name: "a stage event recovers a dropped agent_done",
			events: []pipeline.Event{launch([]string{"bugs", "impl"}, false, true), stage("find"), done("bugs"),
				stage("synthesis")},
			want: []string{ansi.SetProgressBar(33), ansi.SetProgressBar(66)}},
		{name: "a verify start recovers a dropped synthesis start",
			events: []pipeline.Event{launch([]string{"bugs"}, false, false), stage("find"), stage("verify")},
			want:   []string{ansi.SetProgressBar(66)}},
		{name: "an agent finishing after find is over is not find's",
			events: []pipeline.Event{launch([]string{"bugs", "impl"}, false, true), stage("find"),
				stage("synthesis"), done("bugs")},
			want: []string{ansi.SetProgressBar(66)}},
		{name: "an agent outside the roster is not work",
			events: []pipeline.Event{launch([]string{"bugs"}, true, true), stage("find"), done("stranger")},
			want:   nil},
		{name: "a share below one percent stays indeterminate",
			events: []pipeline.Event{launch(names(150), true, true), stage("find"), done("a0"), done("a1")},
			want:   []string{ansi.SetProgressBar(1)}},
		{name: "before the launch nothing changes",
			events: []pipeline.Event{stage("find"), done("bugs"), {Kind: pipeline.EventAgentActivity, Agent: "bugs"}},
			want:   nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &seqWriter{}
			b := &termBar{w: w, sent: ansi.SetIndeterminateProgressBar}
			for _, ev := range tc.events {
				b.observe(ev)
			}
			assert.Equal(t, tc.want, w.seqs)
		})
	}
}

func TestTermBar_tee(t *testing.T) {
	resolved := pipeline.Event{Kind: pipeline.EventResolved,
		Launch: &pipeline.Launch{Agents: []pipeline.LaunchAgent{{Name: "bugs"}}}}

	t.Run("forwards the queued tail in order, then clears and closes", func(t *testing.T) {
		src := make(chan pipeline.Event, 4)
		src <- resolved
		src <- pipeline.Event{Kind: pipeline.EventStage, Stage: "find"}
		src <- pipeline.Event{Kind: pipeline.EventAgentDone, Agent: "bugs"}
		close(src)
		out, w := make(chan pipeline.Event), &seqWriter{}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			(&termBar{w: w}).tee(src, out, nil, nil)
		}()

		var got []pipeline.EventKind
		for ev := range out {
			got = append(got, ev.Kind)
		}
		<-ended
		assert.Equal(t, []pipeline.EventKind{pipeline.EventResolved, pipeline.EventStage, pipeline.EventAgentDone}, got)
		assert.Equal(t, []string{ansi.SetIndeterminateProgressBar, ansi.SetProgressBar(100),
			ansi.ResetProgressBar}, w.seqs)
	})

	t.Run("a renderer that exited stops the forwarding, not the bar", func(t *testing.T) {
		src := make(chan pipeline.Event, 2)
		src <- resolved
		src <- pipeline.Event{Kind: pipeline.EventStage}
		close(src)
		gone := make(chan struct{})
		close(gone)
		out, w := make(chan pipeline.Event), &seqWriter{}

		(&termBar{w: w}).tee(src, out, gone, nil)
		_, open := <-out
		assert.False(t, open, "out is closed with nothing forwarded")
		assert.Equal(t, ansi.ResetProgressBar, w.seqs[len(w.seqs)-1])
	})

	t.Run("a tick re-sends while a forward waits on the renderer", func(t *testing.T) {
		src, out, tick := make(chan pipeline.Event), make(chan pipeline.Event), make(chan time.Time)
		w := &chanWriter{ch: make(chan string, 8)}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			(&termBar{w: w}).tee(src, out, nil, tick)
		}()
		assert.Equal(t, ansi.SetIndeterminateProgressBar, <-w.ch)

		src <- resolved
		tick <- time.Time{}
		assert.Equal(t, ansi.SetIndeterminateProgressBar, <-w.ch, "the current state goes out again")

		assert.Equal(t, pipeline.EventResolved, (<-out).Kind)
		close(src)
		assert.Equal(t, ansi.ResetProgressBar, <-w.ch)
		<-ended
	})
}

func TestRun_terminalProgressBar(t *testing.T) {
	base := func(t *testing.T) options {
		t.Helper()
		return options{
			Task: "pr-1", Run: "round-1", TasksDir: taskRoot(t), Profile: "focused", Lenses: []string{"bugs"},
			StaggerDelay: 30 * time.Second, MaxParallel: 4, NoSynthesis: true, NoVerify: true,
		}
	}
	found := executor.Result{StructuredOutput: json.RawMessage(`{"findings":[]}`)}
	agterm := func(k string) string { return map[string]string{"TERM_PROGRAM": "agterm"}[k] }

	t.Run("under --no-tui the bar opens its own terminal and is cleared before run returns", func(t *testing.T) {
		o := base(t)
		o.NoTUI = true
		r := newRunOpts(t, o)
		r.result = found
		ro := r.opts()
		ro.getenv = agterm
		path := filepath.Join(t.TempDir(), "tty")
		ro.openTTY = func() (*os.File, error) { return os.Create(path) } //nolint:gosec // test temp dir

		assert.Equal(t, 0, run(ro))
		data, err := os.ReadFile(path) //nolint:gosec // test temp dir
		require.NoError(t, err)
		bar := string(data)
		assert.True(t, strings.HasPrefix(bar, ansi.SetIndeterminateProgressBar), bar)
		assert.Contains(t, bar, ansi.SetProgressBar(100))
		assert.True(t, strings.HasSuffix(bar, ansi.ResetProgressBar), bar)
		assert.NotContains(t, r.stdout.String(), "\x1b]9;4", "never on stdout")
		assert.Contains(t, r.stderr.String(), "── find ──", "the plain renderer still gets the events")
	})

	t.Run("under the tui the bar shares the tty and is cleared before run returns", func(t *testing.T) {
		r := newRunOpts(t, base(t))
		r.result = found
		ro := r.opts()
		ro.getenv = agterm
		open, frames, press := ttyPair(t)
		ro.openTTY = open
		holdKey(t, press)

		assert.Equal(t, 0, run(ro))
		assert.Contains(t, frames(), ansi.SetProgressBar(100))
		assert.Contains(t, frames(), ansi.ResetProgressBar)
		assert.NotContains(t, r.stdout.String(), "\x1b]9;4", "never on stdout")
	})

	t.Run("an unsupported terminal gets no bar", func(t *testing.T) {
		o := base(t)
		o.NoTUI = true
		r := newRunOpts(t, o)
		r.result = found
		ro := r.opts()
		ro.getenv = func(string) string { return "" }
		ro.openTTY = func() (*os.File, error) {
			t.Error("the terminal is not opened for a bar it would not show")
			return nil, os.ErrNotExist
		}

		assert.Equal(t, 0, run(ro))
		assert.Contains(t, r.stderr.String(), "── find ──")
	})

	t.Run("a supported terminal with no tty to open gets no bar", func(t *testing.T) {
		o := base(t)
		o.NoTUI = true
		r := newRunOpts(t, o)
		r.result = found
		ro := r.opts()
		ro.getenv = agterm
		ro.openTTY = func() (*os.File, error) { return nil, os.ErrNotExist }

		assert.Equal(t, 0, run(ro))
		assert.Contains(t, r.stderr.String(), "── find ──")
		assert.NotContains(t, r.stdout.String(), "\x1b]9;4")
	})
}

func names(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "a" + strconv.Itoa(i)
	}
	return out
}

type seqWriter struct{ seqs []string }

func (w *seqWriter) Write(p []byte) (int, error) {
	w.seqs = append(w.seqs, string(p))
	return len(p), nil
}

type chanWriter struct{ ch chan string }

func (w *chanWriter) Write(p []byte) (int, error) {
	w.ch <- string(p)
	return len(p), nil
}
