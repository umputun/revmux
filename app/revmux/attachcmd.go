package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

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
	}), tea.WithInput(tty), tea.WithOutput(tty), tea.WithAltScreen())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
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
	if runErr != nil && !errors.Is(runErr, tea.ErrInterrupted) {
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
		rep, repErr := f.round.Report()
		if repErr != nil {
			f.send(ui.NoticeMsg(f.clean(repErr.Error(), "")))
			f.send(ui.EndedMsg("report unreadable"))
			return nil
		}
		f.cleanReport(&rep)
		f.send(ui.CompletedMsg{Report: rep})
	case archive.RoundIncomplete:
		f.send(ui.EndedMsg("ended without a report"))
	default:
	}
	return nil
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
		f.cleanEvent(&ev)
		batch = append(batch, ev)
	}
	if len(batch) > 0 {
		f.send(batch)
	}
	for _, text := range bad {
		f.send(ui.NoticeMsg(f.clean(text, "")))
	}
}

// cleanEvent leaves the launch block's own fields alone, since its layout cleans them. The agent names there
// also become rows, and a line break in one would split the table.
func (f *follower) cleanEvent(ev *pipeline.Event) {
	ev.Agent, ev.Stage, ev.Text = f.clean(ev.Agent, ""), f.clean(ev.Stage, ""), f.clean(ev.Text, "")
	if ev.Launch != nil {
		for i := range ev.Launch.Agents {
			ev.Launch.Agents[i].Name = f.clean(ev.Launch.Agents[i].Name, "")
		}
	}
}

// cleanReport keeps the line breaks and tabs of the fields that are documents.
func (f *follower) cleanReport(rep *finding.Report) {
	for i := range rep.Findings {
		v := &rep.Findings[i]
		v.File, v.Title = f.clean(v.File, ""), f.clean(v.Title, "")
		v.Body, v.Fix, v.Reason = f.clean(v.Body, "\n\t"), f.clean(v.Fix, "\n\t"), f.clean(v.Reason, "\n\t")
		v.Severity = finding.Severity(f.clean(string(v.Severity), ""))
		v.Verdict = finding.Verdict(f.clean(string(v.Verdict), ""))
		for _, names := range [][]string{v.Sources, v.Lenses} {
			for j := range names {
				names[j] = f.clean(names[j], "")
			}
		}
	}
}

// clean replaces control characters other than those in keep. The round is a file a model's text went
// into, so an escape sequence in it would otherwise reach the terminal.
func (*follower) clean(text, keep string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !strings.ContainsRune(keep, r) {
			return unicode.ReplacementChar
		}
		return r
	}, text)
}
