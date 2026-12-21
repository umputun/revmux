package main

import (
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/revmux/mocks"
	"github.com/umputun/revmux/app/task"
	"github.com/umputun/revmux/app/ui"
)

func TestParseArgs_attachSubcommand(t *testing.T) {
	isolate(t)
	o, err := parseArgs([]string{"attach", "--task", "pr-1", "--run", "01-initial"})
	require.NoError(t, err)
	assert.True(t, o.showAttach)
	assert.Equal(t, "pr-1", o.Task)

	o, err = parseArgs([]string{"--task", "pr-1", "--run", "01-initial"})
	require.NoError(t, err)
	assert.False(t, o.showAttach)
}

func TestRun_attachRefusals(t *testing.T) {
	root := taskRoot(t)
	tests := []struct {
		name    string
		opts    options
		wantErr string
	}{
		{name: "no run", opts: options{Task: "pr-1"}, wantErr: "--run is empty"},
		{name: "unknown task", opts: options{Task: "pr-9", Run: "round-1"}, wantErr: "pr-9"},
		{name: "unknown round", opts: options{Task: "pr-1", Run: "round-9"}, wantErr: "revmux new --task pr-1 --run round-9"},
		{name: "no terminal", opts: options{Task: "pr-1", Run: "round-1"}, wantErr: "needs a terminal"},
		{name: "no-tui", opts: options{Task: "pr-1", Run: "round-1", NoTUI: true}, wantErr: "needs a terminal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.showAttach, tt.opts.TasksDir = true, root
			r := newRunOpts(t, tt.opts)
			assert.Equal(t, 2, run(r.opts()))
			assert.Empty(t, r.stdout.String())
			assert.Contains(t, r.stderr.String(), tt.wantErr)
		})
	}
}

func TestRun_attach(t *testing.T) {
	root := taskRoot(t)
	r := newRunOpts(t, options{Task: "pr-1", Run: "round-1", TasksDir: root, AutoExit: time.Second, showAttach: true})
	ro := r.opts()
	open, frames, press := ttyPair(t)
	ro.openTTY = open
	code := make(chan int, 1)
	go func() { code <- run(ro) }()
	shows := func(text string) {
		t.Helper()
		require.Eventually(t, func() bool { return strings.Contains(frames(), text) }, 10*time.Second, 20*time.Millisecond, text)
	}

	shows("waiting for the first agent")
	arc, err := archive.New(task.Round{TasksDir: root, Task: "pr-1", Run: "round-1"})
	require.NoError(t, err)
	defer arc.Close()
	events, err := arc.Writer(task.EventsFile)
	require.NoError(t, err)
	defer events.Close()
	write := func(ev pipeline.Event) {
		t.Helper()
		ev.At = time.Now()
		require.NoError(t, json.NewEncoder(events).Encode(ev))
	}
	write(pipeline.Event{Kind: pipeline.EventResolved, Launch: &pipeline.Launch{Agents: []pipeline.LaunchAgent{{Name: "bugs"}}}})
	shows("bugs")
	write(pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: "bugs", Text: "reading-the-diff"})
	shows("reading-the-diff")

	require.NoError(t, press("q"))
	assert.Equal(t, 0, <-code)
	assert.Empty(t, r.stdout.String())
	assert.Empty(t, r.stderr.String())
	state, err := reader(t, root).State()
	require.NoError(t, err)
	assert.Equal(t, archive.RoundActive, state, "closing the view leaves the review running")
}

func TestRun_attachInterrupted(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGINT)
	defer signal.Stop(guard)

	r := newRunOpts(t, options{Task: "pr-1", Run: "round-1", TasksDir: taskRoot(t), showAttach: true})
	ro := r.opts()
	open, frames, _ := ttyPair(t)
	ro.openTTY = open
	code := make(chan int, 1)
	go func() { code <- run(ro) }()
	require.Eventually(t, func() bool { return strings.Contains(frames(), "waiting for the first agent") }, 10*time.Second, 20*time.Millisecond)

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGINT))
	select {
	case got := <-code:
		assert.Equal(t, 0, got)
	case <-time.After(10 * time.Second):
		require.Fail(t, "attach did not close on an interrupt")
	}
	assert.Empty(t, r.stdout.String())
	assert.Empty(t, r.stderr.String())
}

func TestRun_attachIgnoresAutoExit(t *testing.T) {
	root := taskRoot(t)
	archived(t, root, pipeline.Event{Kind: pipeline.EventStage, Stage: "find"}, `{"findings":[]}`)
	r := newRunOpts(t, options{Task: "pr-1", Run: "round-1", TasksDir: root, AutoExit: time.Minute, showAttach: true})
	ro := r.opts()
	open, frames, press := ttyPair(t)
	ro.openTTY = open
	code := make(chan int, 1)
	go func() { code <- run(ro) }()
	require.Eventually(t, func() bool {
		return strings.Contains(frames(), "q to quit") || strings.Contains(frames(), "closing in")
	},
		10*time.Second, 20*time.Millisecond)
	assert.NotContains(t, frames(), "closing in")
	require.NoError(t, press("q"))
	assert.Equal(t, 0, <-code)
}

func TestFollower_lastEventComesWithTheFinalState(t *testing.T) {
	var written []byte
	rd := &mocks.RoundMock{
		StateFunc: func() (archive.RoundState, error) {
			written = []byte(`{"kind":"agent_done","agent":"bugs"}` + "\n")
			return archive.RoundReported, nil
		},
		NextFunc:   func() ([]byte, error) { return written, nil },
		ReportFunc: func() (finding.Report, error) { return finding.Report{}, nil },
	}
	f, sent := follow(t, taskRoot(t))
	f.round = rd
	require.NoError(t, f.run(t.Context()))
	require.Len(t, *sent, 3)
	assert.Equal(t, ui.EventsMsg{{Kind: pipeline.EventAgentDone, Agent: "bugs"}}, (*sent)[1])
	assert.IsType(t, ui.CompletedMsg{}, (*sent)[2])
}

func TestFollower_poll(t *testing.T) {
	start := pipeline.Event{Kind: pipeline.EventStage, Stage: "find"}

	t.Run("a finished round", func(t *testing.T) {
		root := taskRoot(t)
		archived(t, root, start, `{"findings":[{"title":"a\u001b[2Jb","file":"f\u001b","body":"one\n\ttwo\u001b","fix":"x\u001b\n","reason":"r\u001b\n",`+
			`"severity":"major\u001b","verdict":"confirmed\u001b","sources":["x\u001b"],"lenses":["l\u001b"]}]}`)
		f, sent := follow(t, root)
		require.NoError(t, f.run(t.Context()))

		require.Len(t, *sent, 3)
		assert.IsType(t, ui.InputsMsg{}, (*sent)[0])
		assert.Equal(t, ui.EventsMsg{start}, (*sent)[1])
		done, ok := (*sent)[2].(ui.CompletedMsg)
		require.True(t, ok)
		assert.Equal(t, []finding.Finding{{Title: "a\uFFFD[2Jb", File: "f\uFFFD", Body: "one\n\ttwo\uFFFD", Fix: "x\uFFFD\n",
			Reason: "r\uFFFD\n", Severity: "major\uFFFD", Verdict: "confirmed\uFFFD", Sources: []string{"x\uFFFD"}, Lenses: []string{"l\uFFFD"}}}, done.Report.Findings)
	})

	t.Run("an unreadable report", func(t *testing.T) {
		root := taskRoot(t)
		archived(t, root, start, `{"findings":`)
		f, sent := follow(t, root)
		require.NoError(t, f.run(t.Context()))
		require.Len(t, *sent, 4)
		assert.Contains(t, (*sent)[2], "decode")
		assert.Equal(t, ui.EndedMsg("report unreadable"), (*sent)[3])
	})

	t.Run("a round killed before its report", func(t *testing.T) {
		root := taskRoot(t)
		archived(t, root, start, "")
		f, sent := follow(t, root)
		require.NoError(t, f.run(t.Context()))
		assert.Equal(t, ui.EndedMsg("ended without a report"), (*sent)[len(*sent)-1])
	})

	t.Run("a round removed while it is watched", func(t *testing.T) {
		root := taskRoot(t)
		arc, err := archive.New(task.Round{TasksDir: root, Task: "pr-1", Run: "round-1"})
		require.NoError(t, err)
		defer arc.Close()
		w, err := arc.Writer(task.EventsFile)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		f, _ := follow(t, root)
		require.NoError(t, f.poll())
		require.Equal(t, archive.RoundActive, f.state)
		require.NoError(t, os.RemoveAll(filepath.Join(root, "pr-1", "round-1")))
		require.ErrorContains(t, f.run(t.Context()), "read inputs")
	})
}

func TestFollower_events(t *testing.T) {
	f, sent := follow(t, taskRoot(t))
	f.events([]byte(`{"kind":"agent_activity","agent":"b\u001bu\ngs","text":"a\u001b]0;x\u0007b"}` + "\n" + `{"kind":"stage","stage":"fi\u001bnd"}` + "\n" + `{"kind":` + "\n" +
		`{"kind":"resolved","launch":{"agents":[{"name":"i\nmpl"}]}}` + "\n"))

	require.Len(t, *sent, 2)
	assert.Equal(t, ui.EventsMsg{
		{Kind: pipeline.EventAgentActivity, Agent: "b\uFFFDu\uFFFDgs", Text: "a\uFFFD]0;x\uFFFDb"},
		{Kind: pipeline.EventStage, Stage: "fi\uFFFDnd"},
		{Kind: pipeline.EventResolved, Launch: &pipeline.Launch{Agents: []pipeline.LaunchAgent{{Name: "i\uFFFDmpl"}}}},
	}, (*sent)[0])
	assert.Contains(t, (*sent)[1], "unreadable event")
}

func reader(t *testing.T, root string) *archive.Reader {
	t.Helper()
	r, err := archive.OpenReader(task.Round{TasksDir: root, Task: "pr-1", Run: "round-1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func follow(t *testing.T, root string) (*follower, *[]tea.Msg) {
	t.Helper()
	inputs, err := options{Task: "pr-1", Run: "round-1", TasksDir: root}.roundInputs()
	require.NoError(t, err)
	sent := &[]tea.Msg{}
	return &follower{round: reader(t, root), inputs: inputs, send: func(m tea.Msg) { *sent = append(*sent, m) }}, sent
}

func archived(t *testing.T, root string, ev pipeline.Event, report string) {
	t.Helper()
	arc, err := archive.New(task.Round{TasksDir: root, Task: "pr-1", Run: "round-1"})
	require.NoError(t, err)
	defer arc.Close()
	line, err := json.Marshal(ev)
	require.NoError(t, err)
	files := []struct{ path, body string }{{task.EventsFile, string(line) + "\n"}}
	if report != "" {
		files = append(files, struct{ path, body string }{task.FindingsFile, report}, struct{ path, body string }{task.ManifestFile, `{"task":"pr-1"}`})
	}
	for _, f := range files {
		w, err := arc.Writer(f.path)
		require.NoError(t, err)
		_, err = io.WriteString(w, f.body)
		require.NoError(t, err)
		require.NoError(t, w.Close())
	}
}
