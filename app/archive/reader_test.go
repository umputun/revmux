package archive

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/task"
)

func TestOpenReader(t *testing.T) {
	root, round := roundUnder(t, "01-initial")
	require.NoError(t, os.Symlink(round, filepath.Join(filepath.Dir(round), "02-linked")))

	tests := []struct {
		name string
		opts task.Round
		want string
	}{
		{name: "no tasks directory", opts: task.Round{Task: taskName, Run: "01-initial"}, want: "tasks directory is empty"},
		{name: "unknown task", opts: task.Round{TasksDir: root, Task: "pr-9", Run: "01-initial"}, want: "open task directory"},
		{name: "unknown round", opts: task.Round{TasksDir: root, Task: taskName, Run: "09-none"}, want: "is not there"},
		{name: "symlinked round", opts: task.Round{TasksDir: root, Task: taskName, Run: "02-linked"}, want: "is a symlink"},
		{name: "run name with a separator", opts: task.Round{TasksDir: root, Task: taskName, Run: "a/b"}, want: "path separator"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := OpenReader(tt.opts)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestReader_Next(t *testing.T) {
	r, round := readerUnder(t)
	path := filepath.Join(round, eventsFile)

	got, err := r.Next()
	require.NoError(t, err)
	assert.Empty(t, got, "no events.jsonl yet")

	steps := []struct{ name, write, want string }{
		{name: "two whole lines", write: "one\ntwo\n", want: "one\ntwo\n"},
		{name: "nothing new", write: "", want: ""},
		{name: "a line cut short is held back", write: "three\nfo", want: "three\n"},
		{name: "still cut short", write: "u", want: ""},
		{name: "completed with the next one", write: "r\nfive\n", want: "four\nfive\n"},
	}
	for _, st := range steps {
		appendTo(t, path, st.write)
		got, err = r.Next()
		require.NoError(t, err, st.name)
		assert.Equal(t, st.want, string(got), st.name)
	}
}

func TestReader_Next_unreadable(t *testing.T) {
	r, round := readerUnder(t)
	require.NoError(t, os.Mkdir(filepath.Join(round, eventsFile), 0o750))
	_, err := r.Next()
	require.ErrorContains(t, err, "read ")
}

func TestReader_State(t *testing.T) {
	t.Run("nobody claimed the round", func(t *testing.T) {
		r, _ := readerUnder(t)
		assertState(t, r, RoundPending)
	})

	t.Run("claimed, with no events yet", func(t *testing.T) {
		r, round := readerUnder(t)
		marker := filepath.Join(round, manifestFile)
		require.NoError(t, os.WriteFile(marker, nil, 0o000), "a probe would fail to open it")
		assertState(t, r, RoundPending)
		fi, err := os.Stat(marker)
		require.NoError(t, err)
		assert.Zero(t, fi.Size())
	})

	t.Run("held by a live run, then finished", func(t *testing.T) {
		r, round := readerUnder(t)
		a := archiveOn(t, round)
		appendTo(t, filepath.Join(round, eventsFile), "")
		assertState(t, r, RoundActive)
		assertState(t, r, RoundActive)

		writeVia(t, a, manifestFile, `{}`)
		assertState(t, r, RoundReported)
	})

	t.Run("a run that ended without a report", func(t *testing.T) {
		r, round := readerUnder(t)
		a := archiveOn(t, round)
		appendTo(t, filepath.Join(round, eventsFile), "{}\n")
		require.NoError(t, a.Close())
		assertState(t, r, RoundIncomplete)
	})

	t.Run("a read-only copy of a round that ended without a report", func(t *testing.T) {
		r, round := readerUnder(t)
		require.NoError(t, os.WriteFile(filepath.Join(round, manifestFile), nil, 0o400))
		appendTo(t, filepath.Join(round, eventsFile), "{}\n")
		assertState(t, r, RoundIncomplete)
	})

	t.Run("a final state is not probed again", func(t *testing.T) {
		r, round := readerUnder(t)
		marker := filepath.Join(round, manifestFile)
		require.NoError(t, os.WriteFile(marker, nil, 0o600))
		appendTo(t, filepath.Join(round, eventsFile), "{}\n")
		assertState(t, r, RoundIncomplete)
		require.NoError(t, os.Remove(marker))
		assertState(t, r, RoundIncomplete)
	})

	t.Run("a marker that is not a file", func(t *testing.T) {
		r, round := readerUnder(t)
		require.NoError(t, os.Mkdir(filepath.Join(round, manifestFile), 0o750))
		_, err := r.State()
		require.ErrorContains(t, err, "is not a regular file")
	})

	t.Run("events without a marker", func(t *testing.T) {
		r, round := readerUnder(t)
		appendTo(t, filepath.Join(round, eventsFile), "{}\n")
		_, err := r.State()
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestRoundState_Final(t *testing.T) {
	assert.False(t, RoundPending.Final())
	assert.False(t, RoundActive.Final())
	assert.True(t, RoundReported.Final())
	assert.True(t, RoundIncomplete.Final())
}

func TestReader_State_finishingRunIsNeverIncomplete(t *testing.T) {
	for range 50 {
		r, round := readerUnder(t)
		a := archiveOn(t, round)
		appendTo(t, filepath.Join(round, eventsFile), "{}\n")

		done := make(chan error, 1)
		go func() { done <- finish(a) }()
		for {
			st, err := r.State()
			require.NoError(t, err)
			require.NotEqual(t, RoundIncomplete, st)
			if st == RoundReported {
				break
			}
		}
		require.NoError(t, <-done)
	}
}

func TestReader_Report(t *testing.T) {
	r, round := readerUnder(t)
	path := filepath.Join(round, findingsFile)

	_, err := r.Report()
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, os.WriteFile(path, []byte(`{"findings":[`), 0o600))
	_, err = r.Report()
	require.ErrorContains(t, err, "decode "+path)

	require.NoError(t, os.WriteFile(path, []byte(`{"findings":[{"title":"leak","severity":"major"}]}`), 0o600))
	rep, err := r.Report()
	require.NoError(t, err)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, "leak", rep.Findings[0].Title)
	assert.Equal(t, finding.Major, rep.Findings[0].Severity)
}

func readerUnder(t *testing.T) (r *Reader, round string) {
	t.Helper()
	root, round := roundUnder(t, "01-initial")
	r, err := OpenReader(task.Round{TasksDir: root, Task: taskName, Run: "01-initial"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r, round
}

func archiveOn(t *testing.T, round string) *Archive {
	t.Helper()
	a, err := New(task.Round{TasksDir: filepath.Dir(filepath.Dir(round)), Task: taskName, Run: filepath.Base(round)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func finish(a *Archive) error {
	w, err := a.Writer(manifestFile)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(`{}`))
	return errors.Join(err, w.Close(), a.Close())
}

func assertState(t *testing.T, r *Reader, want RoundState) {
	t.Helper()
	got, err := r.State()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // path built from t.TempDir
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func writeVia(t *testing.T, a *Archive, name, body string) {
	t.Helper()
	w, err := a.Writer(name)
	require.NoError(t, err)
	_, err = w.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, w.Close())
}
