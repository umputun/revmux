package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/task"
	"github.com/umputun/revmux/app/ui"
)

const attachInterval = time.Second

// attachCmd is the `revmux attach` subcommand. It only records the selection: go-flags calls Execute from
// inside parseArgs, before the terminal opener is injected, so the view is started by run.
type attachCmd struct {
	opts *options
}

// Execute records that the attach command was selected.
func (c *attachCmd) Execute([]string) error { //nolint:unparam // the signature is flags.Commander's
	c.opts.showAttach = true
	return nil
}

// attach shows the round named by --task and --run in the terminal UI until the reader closes it. It
// only reads the round, so closing it leaves a running review alone, and stdout stays empty.
func (o runOpts) attach() error {
	inputs, err := o.opts.roundInputs()
	if err != nil {
		return err
	}
	rd, err := archive.OpenReader(task.Round{TasksDir: o.opts.TasksDir, Task: o.opts.Task, Run: o.opts.Run})
	if err != nil {
		return fmt.Errorf("open round: %w", err)
	}
	defer rd.Close()

	// not closed here for the reason render gives: bubbletea may still be reading its size
	tty := o.tty()
	if tty == nil {
		return errors.New("revmux attach needs a terminal, and does not run with --no-tui")
	}
	prog := tea.NewProgram(ui.New(ui.ModelConfig{
		Attached: true, Output: tty, Task: o.opts.Task, Run: o.opts.Run, Roots: o.displayRoots(),
	}), tea.WithInput(tty), tea.WithOutput(tty), tea.WithAltScreen(), tea.WithoutSignalHandler())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// bubbletea's own handler shuts down on SIGINT without waiting for its input loop, which may still read
	// the cancel reader's pipe as it is closed. Quit waits for the loop.
	interrupted, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(interrupted, prog.Quit)
	followed := make(chan error, 1)
	go func() {
		followErr := (&follower{round: rd, inputs: inputs, send: prog.Send}).run(ctx)
		if followErr != nil {
			prog.Quit()
		}
		followed <- followErr
	}()

	_, runErr := prog.Run()
	cancel()
	if followErr := <-followed; followErr != nil {
		return fmt.Errorf("follow round: %w", followErr)
	}
	if runErr != nil {
		return fmt.Errorf("terminal ui: %w", runErr)
	}
	return nil
}

//go:generate moq -out mocks/round.go -pkg mocks -skip-ensure -fmt goimports . round:RoundMock

// round is the part of a round the follower reads, satisfied by *archive.Reader.
type round interface {
	Next() ([]byte, error)
	State() (archive.RoundState, error)
	Report() (finding.Report, error)
}

type follower struct {
	round  round
	inputs func() ([]ui.InputDocument, error)
	send   func(tea.Msg)
	state  archive.RoundState
}

func (f *follower) run(ctx context.Context) error {
	tick := time.NewTicker(attachInterval)
	defer tick.Stop()
	for {
		if err := f.poll(); err != nil {
			return err
		}
		if f.state.Final() {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (f *follower) poll() error {
	// the state goes first: a final one then comes with every event the run wrote
	state, err := f.round.State()
	if err != nil {
		return fmt.Errorf("read state: %w", err)
	}
	lines, err := f.round.Next()
	if err != nil {
		return fmt.Errorf("read events: %w", err)
	}
	if state != f.state {
		// the first poll loads them, and a review that starts later may add an inherited profile
		docs, inputsErr := f.inputs()
		if inputsErr != nil {
			return fmt.Errorf("read inputs: %w", inputsErr)
		}
		f.send(ui.InputsMsg(docs))
		f.state = state
	}
	f.events(lines)

	switch state {
	case archive.RoundReported:
		f.report()
	case archive.RoundIncomplete:
		f.send(ui.EndedMsg("ended without a report"))
	default:
	}
	return nil
}

// report sends the finished report. One that cannot be read ends the view with the reason in the log.
func (f *follower) report() {
	rep, err := f.round.Report()
	if err != nil {
		f.send(ui.NoticeMsg(err.Error()))
		f.send(ui.EndedMsg("report unreadable"))
		return
	}
	f.send(ui.CompletedMsg{Report: rep})
}

// events reports a line that does not decode in the log, since one bad line must not hide the rest of the run.
func (f *follower) events(lines []byte) {
	batch := ui.EventsMsg{}
	bad := []string{}
	for line := range bytes.Lines(lines) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev pipeline.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			bad = append(bad, "unreadable event: "+err.Error())
			continue
		}
		batch = append(batch, ev)
	}
	if len(batch) > 0 {
		f.send(batch)
	}
	for _, text := range bad {
		f.send(ui.NoticeMsg(text))
	}
}
