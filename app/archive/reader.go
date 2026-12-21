package archive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/task"
)

// RoundState is how far a round has got, as far as its files and its lock can tell.
type RoundState string

// Round states. RoundReported and RoundIncomplete are final: no later run can claim such a round.
const (
	// RoundPending is a round with no report and no events.jsonl yet. That includes a run killed before
	// it created the file.
	RoundPending RoundState = "pending"
	// RoundActive is a round a live run holds.
	RoundActive RoundState = "active"
	// RoundReported is a round whose run finished, with findings.json complete.
	RoundReported RoundState = "reported"
	// RoundIncomplete is a round whose run ended without a report.
	RoundIncomplete RoundState = "incomplete"
)

// Final reports whether the state can no longer change.
func (s RoundState) Final() bool { return s == RoundReported || s == RoundIncomplete }

// Reader follows one round from outside the run that writes it. It writes nothing and claims nothing,
// and it is not safe for concurrent use.
type Reader struct {
	dir    string
	root   *os.Root
	offset int64
	final  RoundState
}

// OpenReader opens the round <TasksDir>/<Task>/<Run> for reading. A missing task or round is an error.
func OpenReader(opts task.Round) (*Reader, error) {
	root, dir, err := openRound(opts)
	if err != nil {
		return nil, err
	}
	return &Reader{dir: dir, root: root}, nil
}

// Next returns the complete event lines written since the last call, nil when there are none. A line
// still being written is held back until its newline is there.
func (r *Reader) Next() ([]byte, error) {
	path := filepath.Join(r.dir, task.EventsFile)
	f, err := r.root.Open(task.EventsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	if _, err = f.Seek(r.offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek %s: %w", path, err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end == 0 {
		return nil, nil
	}
	r.offset += int64(end)
	return data[:end], nil
}

// State reports where the round stands. Call it before Next: a final state then comes with every event
// the run wrote.
func (r *Reader) State() (RoundState, error) {
	if r.final != "" {
		return r.final, nil
	}
	ran, err := r.ran()
	if err != nil {
		return "", err
	}
	if ran {
		r.final = RoundReported
		return r.final, nil
	}

	// a round without events may still be claimed, and probing its lock could make that claim fail. A run
	// creates events.jsonl under the lock, and no later run may claim a round holding one.
	if _, err = r.root.Lstat(task.EventsFile); errors.Is(err, fs.ErrNotExist) {
		return RoundPending, nil
	}
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", filepath.Join(r.dir, task.EventsFile), err)
	}

	held, err := r.held()
	if err != nil {
		return "", err
	}
	if held {
		return RoundActive, nil
	}

	// read again: the run may have finished between the first read and the probe
	if ran, err = r.ran(); err != nil {
		return "", err
	}
	r.final = RoundIncomplete
	if ran {
		r.final = RoundReported
	}
	return r.final, nil
}

// Report decodes the round's findings.json, which is complete once State says RoundReported.
func (r *Reader) Report() (finding.Report, error) {
	path := filepath.Join(r.dir, task.FindingsFile)
	data, err := r.root.ReadFile(task.FindingsFile)
	if err != nil {
		return finding.Report{}, fmt.Errorf("read %s: %w", path, err)
	}
	var rep finding.Report
	if err = json.Unmarshal(data, &rep); err != nil {
		return finding.Report{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return rep, nil
}

// Close releases the round's directory handle.
func (r *Reader) Close() error {
	if err := r.root.Close(); err != nil {
		return fmt.Errorf("close round %s: %w", r.dir, err)
	}
	return nil
}

// ran reports whether the round's marker carries a run's record. An absent marker is a round nobody
// has claimed.
func (r *Reader) ran() (bool, error) {
	ran, err := readMarker(r.root, filepath.Join(r.dir, task.ManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return ran, err
}

// held reports whether a live run holds the round. The lock is taken and dropped inside the call, since
// a reader keeping it would make revmux cleanup refuse the task.
func (r *Reader) held() (bool, error) {
	path := filepath.Join(r.dir, task.ManifestFile)
	f, err := r.root.Open(task.ManifestFile)
	if err != nil {
		return false, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	free, err := tryLock(f)
	if err != nil {
		return false, fmt.Errorf("check %s: %w", path, err)
	}
	return !free, nil
}
