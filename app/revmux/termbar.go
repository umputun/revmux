package main

import (
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/umputun/revmux/app/pipeline"
)

// barResend is how often the bar's state is sent again. Ghostty and agterm drop a progress report 15s
// after the last one, so a bar sent only on change would vanish during any long agent.
const barResend = 5 * time.Second

// barSupported reports whether the terminal reads OSC 9;4 as a progress report. The gate is an allowlist
// because some terminals, older iTerm2 among them, read OSC 9 as a desktop notification, and a bar
// re-sent every few seconds would become a stream of notifications there. Ghostty reads it as progress
// from 1.2.0; agterm needs no version, since its Ghostty core always parses 9;4 as progress.
func (o runOpts) barSupported() bool {
	if o.getenv == nil {
		return false
	}
	switch o.getenv("TERM_PROGRAM") {
	case "agterm":
		return true
	case "ghostty":
		return o.versionAtLeast(o.getenv("TERM_PROGRAM_VERSION"), 1, 2)
	}
	return false
}

// versionAtLeast compares the major and minor of a dotted version, ignoring any pre-release or build
// suffix a tip build carries. A version that does not parse is never new enough.
func (o runOpts) versionAtLeast(version string, major, minor int) bool {
	core, _, _ := strings.Cut(version, "-")
	core, _, _ = strings.Cut(core, "+")
	parts := strings.Split(core, ".")
	if len(parts) < 2 {
		return false
	}
	gotMajor, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	gotMinor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}

// termBar reports a run's progress to the terminal with OSC 9;4, as the share of its work finished.
// The work is one unit per roster agent plus one per stage after find that runs. A stage starting
// credits find and every stage before it, which also recovers events the lossy channel dropped. Verify
// holds the share it starts at, since no event says how many groups it will run before they run.
type termBar struct {
	w        io.Writer
	roster   map[string]bool // roster agent names, from the launch
	stages   []string        // stages after find that run, in order, from the launch
	findOver bool            // a later stage started
	credited int             // stages after find known to be finished
	finished map[string]bool // roster agents that finished or degraded during find
	sent     string          // the sequence last written, which a tick sends again
}

// tee is the one reader of the run's events while the bar is shown, forwarding each to out for the
// renderer. An event waiting for the renderer pauses reading but never the ticks, so a renderer stalled
// on a full stderr pipe cannot let the bar expire; the pipeline's drop policy absorbs the backlog. After
// gone closes events are consumed unforwarded. The source closing ends it, after the tail is forwarded.
func (b *termBar) tee(src <-chan pipeline.Event, out chan<- pipeline.Event, gone <-chan struct{}, tick <-chan time.Time) {
	defer close(out)
	b.send(ansi.SetIndeterminateProgressBar)

	in, dst := src, out
	var fwd chan<- pipeline.Event
	var pending pipeline.Event
	for {
		select {
		case ev, ok := <-in:
			if !ok {
				b.send(ansi.ResetProgressBar)
				return
			}
			b.observe(ev)
			if dst != nil {
				pending, in, fwd = ev, nil, dst
			}
		case fwd <- pending:
			in, fwd = src, nil
		case <-gone:
			gone, dst, in, fwd = nil, nil, src, nil
		case <-tick:
			b.send(b.sent)
		}
	}
}

// observe folds one event into the bar and sends the new state when it changed.
func (b *termBar) observe(ev pipeline.Event) {
	switch ev.Kind {
	case pipeline.EventResolved:
		if ev.Launch == nil {
			return
		}
		b.roster, b.finished = map[string]bool{}, map[string]bool{}
		for _, a := range ev.Launch.Agents {
			b.roster[a.Name] = true
		}
		for _, st := range ev.Launch.Stages {
			if !st.Skipped {
				b.stages = append(b.stages, st.Name)
			}
		}
	case pipeline.EventStage:
		if i := slices.Index(b.stages, ev.Stage); i >= 0 {
			b.findOver, b.credited = true, max(b.credited, i)
		}
	case pipeline.EventAgentDone, pipeline.EventAgentDegraded:
		// only find's own agents: a verify group may carry a roster agent's name
		if !b.findOver && b.roster[ev.Agent] {
			b.finished[ev.Agent] = true
		}
	default:
		return
	}
	if seq := b.sequence(); seq != b.sent {
		b.send(seq)
	}
}

// sequence is the escape for the current state: indeterminate until the finished share reaches a
// whole percent, that share after. A 0% bar has no length, so sending one would leave the run looking
// barless until something finished.
func (b *termBar) sequence() string {
	done := len(b.finished)
	if b.findOver {
		done = len(b.roster) + b.credited
	}
	if done == 0 {
		return ansi.SetIndeterminateProgressBar
	}
	pct := done * 100 / (len(b.roster) + len(b.stages))
	if pct == 0 {
		return ansi.SetIndeterminateProgressBar
	}
	return ansi.SetProgressBar(pct)
}

// send writes one sequence. A failed write is not worth a word: the bar is a courtesy, and the terminal
// expires a stale one on its own.
func (b *termBar) send(seq string) {
	b.sent = seq
	_, _ = io.WriteString(b.w, seq)
}
