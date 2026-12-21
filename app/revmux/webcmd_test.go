package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/task"
)

func TestParseArgs_webSubcommand(t *testing.T) {
	dir := isolate(t)
	o, err := parseArgs([]string{"web", "--task", "pr-1", "--run", "01-initial"})
	require.NoError(t, err)
	assert.True(t, o.showWeb)
	assert.Equal(t, 5*time.Minute, o.WebIdle)

	writeConfig(t, filepath.Join(dir, projectDirName), "web-idle = 20m\n")
	o, err = parseArgs([]string{"web", "--task", "pr-1", "--run", "01-initial"})
	require.NoError(t, err)
	assert.Equal(t, 20*time.Minute, o.WebIdle)

	o, err = parseArgs([]string{"web", "--task", "pr-1", "--run", "01-initial", "--web-idle", "90s"})
	require.NoError(t, err)
	assert.Equal(t, 90*time.Second, o.WebIdle)

	o, err = parseArgs([]string{"--task", "pr-1", "--run", "01-initial"})
	require.NoError(t, err)
	assert.False(t, o.showWeb)
}

func TestRun_webRefusals(t *testing.T) {
	root := taskRoot(t)
	tests := []struct {
		name    string
		opts    options
		wantErr string
	}{
		{name: "no run", opts: options{Task: "pr-1", WebIdle: time.Minute}, wantErr: "--run is empty"},
		{name: "no task", opts: options{Run: "round-1", WebIdle: time.Minute}, wantErr: "--task"},
		{name: "unknown task", opts: options{Task: "pr-9", Run: "round-1", WebIdle: time.Minute}, wantErr: "pr-9"},
		{name: "unknown round", opts: options{Task: "pr-1", Run: "round-9", WebIdle: time.Minute}, wantErr: "revmux new --task pr-1 --run round-9"},
		{name: "zero idle", opts: options{Task: "pr-1", Run: "round-1"}, wantErr: "--web-idle must be more than zero, got 0s"},
		{name: "negative idle", opts: options{Task: "pr-1", Run: "round-1", WebIdle: -time.Second}, wantErr: "got -1s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.showWeb, tt.opts.TasksDir = true, root
			r := newRunOpts(t, tt.opts)
			assert.Equal(t, 2, run(r.opts()))
			assert.Empty(t, r.stdout.String())
			assert.Contains(t, r.stderr.String(), tt.wantErr)
		})
	}
}

func TestRunOpts_serveWeb(t *testing.T) {
	t.Run("the address answers and is all that stdout carries", func(t *testing.T) {
		root := taskRoot(t)
		address, stop := serve(t, root)
		assert.Regexp(t, `^http://127\.0\.0\.1:\d+/[A-Z2-7]{26}/$`, address)
		body, _ := fetch(t, address)
		assert.Contains(t, body, "<span>Waiting</span>")
		body, _ = fetch(t, address+"?tab=scope")
		assert.Contains(t, body, "review the diff")
		assert.Empty(t, stop())
		assert.Equal(t, []string{".", "pr-1", "pr-1/round-1", "pr-1/round-1/input", "pr-1/round-1/input/scope.md"}, treeOf(t, root))
	})

	t.Run("a missing scope is said on its tab, an empty one too", func(t *testing.T) {
		for _, present := range []bool{false, true} {
			root := taskRoot(t)
			scope := filepath.Join(root, "pr-1", "round-1", task.InputDir, task.ScopeFile)
			want := "cannot read"
			require.NoError(t, os.Remove(scope))
			if present {
				want = "the file is empty"
				require.NoError(t, os.WriteFile(scope, nil, 0o600))
			}
			address, stop := serve(t, root)
			body, _ := fetch(t, address+"?tab=scope")
			assert.Contains(t, body, want)
			stop()
		}
	})

	t.Run("a context file named goal keeps its own tab", func(t *testing.T) {
		root := taskRoot(t)
		input := filepath.Join(root, "pr-1", "round-1", task.InputDir)
		require.NoError(t, os.MkdirAll(filepath.Join(input, task.ContextDir), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(input, task.GoalFile), []byte("the real goal"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(input, task.ContextDir, "goal"), []byte("a note"), 0o600))
		address, stop := serve(t, root)
		defer stop()
		body, _ := fetch(t, address+"?tab=goal")
		assert.Contains(t, body, "the real goal")
		body, _ = fetch(t, address+"?tab=input%2Fcontext%2Fgoal")
		assert.Contains(t, body, "a note")
	})

	t.Run("an input linked to a file elsewhere in the task is not shown", func(t *testing.T) {
		root := taskRoot(t)
		other := filepath.Join(root, "pr-1", "notes.md")
		require.NoError(t, os.WriteFile(other, []byte("not of this round"), 0o600))
		require.NoError(t, os.Symlink(other, filepath.Join(root, "pr-1", "round-1", task.InputDir, task.GoalFile)))
		address, stop := serve(t, root)
		defer stop()
		body, _ := fetch(t, address+"?tab=goal")
		assert.Contains(t, body, "a link to a file outside the round, not shown")
		assert.NotContains(t, body, "not of this round")
	})

	t.Run("an inherited profile appears once the review starts", func(t *testing.T) {
		root := taskRoot(t)
		round := task.Round{TasksDir: root, Task: "pr-1", Run: "round-1"}
		empty := filepath.Join(root, "pr-1", "round-1", task.InputDir, task.ProfileFile)
		require.NoError(t, os.WriteFile(empty, nil, 0o600))
		address, stop := serve(t, root)
		defer stop()
		body, _ := fetch(t, address+"?tab=profile")
		assert.Contains(t, body, "the file is empty")

		arc, err := archive.New(round)
		require.NoError(t, err)
		defer arc.Close()
		for _, f := range []struct{ path, body string }{{task.ProfileSnapshotFile, "what counts here"}, {task.EventsFile, ""}} {
			w, err := arc.Writer(f.path)
			require.NoError(t, err)
			_, err = io.WriteString(w, f.body)
			require.NoError(t, err)
			require.NoError(t, w.Close())
		}

		_, header := fetch(t, address+"poll?after=0&state=pending&tab=profile")
		assert.Equal(t, "true", header.Get("HX-Refresh"))
		body, _ = fetch(t, address+"?tab=profile")
		assert.Contains(t, body, "<span>Reviewing</span>")
		assert.Contains(t, body, "what counts here")
		assert.Len(t, regexp.MustCompile(`>Profile</a>`).FindAllString(body, -1), 1)
	})

	t.Run("an address nobody can be told is a failure", func(t *testing.T) {
		r := newRunOpts(t, options{Task: "pr-1", Run: "round-1", TasksDir: taskRoot(t), WebIdle: time.Minute})
		ro := r.opts()
		ro.stdout = failingWriter{}
		require.ErrorContains(t, ro.serveWeb(t.Context()), "write web address")
	})
}

func serve(t *testing.T, root string) (address string, stop func() string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	pr, pw := io.Pipe()
	ro := newRunOpts(t, options{Task: "pr-1", Run: "round-1", TasksDir: root, WebIdle: time.Minute}).opts()
	ro.stdout = pw
	done := make(chan error, 1)
	go func() {
		err := ro.serveWeb(ctx)
		_ = pw.CloseWithError(err)
		done <- err
	}()

	var got webAddress
	dec := json.NewDecoder(pr)
	require.NoError(t, dec.Decode(&got))
	return got.URL, func() string {
		rest := make(chan string, 1)
		go func() {
			data, _ := io.ReadAll(io.MultiReader(dec.Buffered(), pr))
			rest <- string(data)
		}()
		cancel()
		require.NoError(t, <-done, "a canceled viewer is not a failure")
		return regexp.MustCompile(`\s+`).ReplaceAllString(<-rest, "")
	}
}

func fetch(t *testing.T, address string) (string, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(body), resp.Header
}
