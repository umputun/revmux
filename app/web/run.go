package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/prompt"
	"github.com/umputun/revmux/app/ui"
)

const (
	agentWaiting  = "waiting"
	agentRunning  = "running"
	agentRetrying = "retrying"
	agentLimited  = "limited"
	agentDone     = "done"
	agentDegraded = "degraded"
	agentStopped  = "stopped" // the run ended before this agent did
)

const (
	entryStage = "stage"
	entryTool  = "tool"

	axisWidth = 1000.0 // the time axis in SVG user units
	markStep  = 3.0    // marks closer than this many units are drawn once
)

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type run struct {
	roots   ui.DisplayRoots
	launch  *pipeline.Launch
	agents  []*agent
	entries []entry
	stages  []stage
	found   []finding.Finding
	first   time.Time
	last    time.Time
	over    bool // the round is final, so the newest event ends every clock
}

type stage struct {
	name string
	at   time.Time
}

// agent is one process's row: a roster agent, a stage or a verify group.
type agent struct {
	name     string
	class    string
	hex      string // set when the class is not one of the static palette's
	rostered bool
	state    string
	last     string
	tool     bool // last is a tool call, shown as typed
	started  time.Time
	updated  time.Time
	beat     time.Time
	pending  string
	marks    []time.Time
}

// entry is one log line. Launch is set instead of Text on the block that opens the log.
type entry struct {
	At     time.Time
	Agent  string
	Class  string
	Kind   string
	Text   string
	Launch [][]string
}

// board is the agent table, with every position on the axis already computed.
type board struct {
	Rows   []boardRow
	Stages []stageLabel
	Edges  string
}

type boardRow struct {
	Name, Class, State, Time, Last string
	URL                            string
	Current, Tool                  bool
	X, Width                       float64
	Marks                          string
}

type stageLabel struct{ Name, X string }

// feed folds complete event lines in. A line that does not decode becomes a log entry saying so, since
// one bad line must not hide the rest of the run.
func (r *run) feed(lines []byte) {
	for line := range bytes.Lines(lines) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev pipeline.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			r.entries = append(r.entries, entry{At: r.last, Text: "unreadable event: " + err.Error()})
			continue
		}
		r.apply(ev)
	}
}

// apply folds one event in. A new pipeline.EventKind needs a case here or in agent.track.
func (r *run) apply(ev pipeline.Event) {
	if r.first.IsZero() {
		r.first = ev.At
	}
	if ev.At.After(r.last) {
		r.last = ev.At
	}

	switch ev.Kind {
	case pipeline.EventStage:
		r.stages = append(r.stages, stage{name: ev.Stage, at: ev.At})
		r.entries = append(r.entries, entry{At: ev.At, Kind: entryStage, Text: ev.Stage})
		return
	case pipeline.EventResolved:
		if ev.Launch == nil {
			return
		}
		r.launch = ev.Launch
		for _, la := range ev.Launch.Agents {
			r.add(la.Name, la.Color).rostered = true
		}
		r.entries = append(r.entries, entry{At: ev.At, Launch: r.roots.Items(*ev.Launch)})
		return
	case pipeline.EventRunCanceled:
		r.entries = append(r.entries, entry{At: ev.At, Kind: entryStage, Text: "canceled during " + ev.Stage + ": " + ev.Text})
		return
	default:
	}
	if ev.Agent == "" {
		return
	}

	a := r.agent(ev.Agent)
	text, kind := a.track(ev), ""
	if ev.Kind == pipeline.EventFindings {
		r.count(ev)
	}
	if ev.Kind == pipeline.EventAgentProgress {
		if ev.Text != "" {
			a.pending = ev.Text
		}
		if !a.due(ev.At) {
			return
		}
		text, a.pending, kind = a.pending, "", entryTool
	}
	if text == "" {
		return
	}
	r.entries = append(r.entries, entry{At: ev.At, Agent: a.name, Class: a.class, Kind: kind, Text: text})
	a.beat = ev.At
}

// count folds a findings event into what the run has raised. A roster agent adds to it and a stage
// replaces it, since synthesis reports again what the finders already did.
func (r *run) count(ev pipeline.Event) {
	if !r.agent(ev.Agent).rostered {
		r.found = nil
	}
	r.found = append(r.found, ev.Findings...)
}

// agent returns the named agent, adding a row for one the launch record does not name. A round with no
// launch record has no roster to ask, so there it is whoever appeared before the second stage.
func (r *run) agent(name string) *agent {
	if a := r.find(name); a != nil {
		return a
	}
	a := r.add(name, "")
	a.rostered = r.launch == nil && len(r.stages) <= 1
	return a
}

// find looks an agent up without adding one, since the name may come from a request.
func (r *run) find(name string) *agent {
	for _, a := range r.agents {
		if a.name == name {
			return a
		}
	}
	return nil
}

// add opens a row. The color is untrusted: anything that is neither a palette index nor #RRGGBB gets
// the color derived from the name.
func (r *run) add(name, color string) *agent {
	a := &agent{name: name, state: agentWaiting}
	if hexColor.MatchString(color) {
		a.hex = strings.ToLower(color[1:])
		a.class = "c-" + a.hex
	} else {
		idx, err := strconv.Atoi(color)
		if err != nil || idx < 0 || idx > 15 {
			idx, _ = strconv.Atoi(prompt.DerivedSpec(name).Color)
		}
		a.class = "c-" + strconv.Itoa(idx)
	}
	r.agents = append(r.agents, a)
	return a
}

// styles is one rule per #RRGGBB color in use. Every value in it matched hexColor.
func (r *run) styles() template.CSS {
	var sb strings.Builder
	for _, a := range r.agents {
		if a.hex != "" {
			fmt.Fprintf(&sb, ".c-%[1]s{color:#%[1]s}", a.hex)
		}
	}
	return template.CSS(sb.String()) //nolint:gosec // six hex digits per rule, checked in add
}

// log returns the entries after the first n, all of them or one agent's.
func (r *run) log(agent string, after int) []entry {
	rest := r.entries[min(after, len(r.entries)):]
	if agent == "" {
		return rest
	}
	out := []entry{}
	for _, e := range rest {
		if e.Agent == agent {
			out = append(out, e)
		}
	}
	return out
}

func (r *run) elapsed(now time.Time) time.Duration {
	return r.until(now).Sub(r.first)
}

// until is the moment every running clock is measured to: now, or the newest event once the round is
// final.
func (r *run) until(now time.Time) time.Time {
	if r.over || now.Before(r.last) {
		return r.last
	}
	return now
}

// board lays the agents out on one time axis running from the first event to now.
func (r *run) board(now time.Time) board {
	now = r.until(now)
	total := max(now.Sub(r.first), time.Second)
	at := func(t time.Time) float64 {
		x := float64(t.Sub(r.first)) / float64(total) * axisWidth
		return math.Round(min(max(x, 0), axisWidth)*10) / 10
	}

	out := board{Rows: make([]boardRow, 0, len(r.agents)), Stages: make([]stageLabel, len(r.stages))}
	var edges strings.Builder
	limit := 100.0
	for i := len(r.stages) - 1; i >= 0; i-- {
		st := r.stages[i]
		if i > 0 {
			fmt.Fprintf(&edges, "M%v 0v20", at(st.at))
		}
		// a label starts at its boundary, moved left when it would run into the next one
		x := max(0, min(at(st.at)/axisWidth*100, limit-float64(len(st.name))*1.5-1))
		out.Stages[i] = stageLabel{Name: st.name, X: strconv.FormatFloat(x, 'f', 1, 64) + "%"}
		limit = x
	}
	out.Edges = edges.String()

	for _, a := range r.agents {
		row := boardRow{Name: a.name, Class: a.class, State: a.state, Last: a.last, Tool: a.tool}
		if r.over && !a.finished() {
			row.State = agentStopped
		}
		if !a.started.IsZero() {
			end := now
			if a.finished() {
				end = a.updated
			}
			row.Time = clock(end.Sub(a.started))
			row.X = at(a.started)
			row.Width = max(2, math.Round((at(end)-row.X)*10)/10)
		}
		var marks strings.Builder
		prev := -markStep
		for _, m := range a.marks {
			if x := at(m); x-prev >= markStep {
				fmt.Fprintf(&marks, "M%v 3v14", x)
				prev = x
			}
		}
		row.Marks = marks.String()
		out.Rows = append(out.Rows, row)
	}
	return out
}

// track folds the event into the row and returns its log line. The texts are those of the TUI, and an
// unknown kind returns nothing.
func (a *agent) track(ev pipeline.Event) string {
	if a.started.IsZero() {
		a.started = ev.At
	}
	if ev.At.After(a.updated) {
		a.updated = ev.At
	}

	a.tool = ev.Kind == pipeline.EventAgentProgress
	switch ev.Kind {
	case pipeline.EventAgentStarted:
		a.state, a.started, a.last = agentRunning, ev.At, "started"
		if ev.Text != "" {
			a.last += " [" + ev.Text + "]"
		}
	case pipeline.EventAgentActivity, pipeline.EventAgentState:
		a.state, a.last = agentRunning, ev.Text
		a.marks = append(a.marks, ev.At)
	case pipeline.EventAgentProgress:
		a.state, a.last = agentRunning, ev.Text
		a.marks = append(a.marks, ev.At)
		return ""
	case pipeline.EventAgentDone:
		a.state, a.last = agentDone, "done"
		if ev.Text != "" {
			a.last += ", " + ev.Text
		}
	case pipeline.EventAgentRetried:
		a.state, a.last = agentRetrying, "retrying: "+ev.Text
	case pipeline.EventAgentDegraded:
		a.state, a.last = agentDegraded, "degraded: "+ev.Text
	case pipeline.EventFindings:
		a.last = strconv.Itoa(len(ev.Findings)) + " findings emitted"
		return ""
	case pipeline.EventDropped:
		return ev.Text
	case pipeline.EventRateLimit:
		a.state, a.last = agentLimited, "rate limited: "+ev.Text
	default:
		return ""
	}
	return a.last
}

// due reports whether the agent has been quiet long enough for a tool call to earn a log line.
func (a *agent) due(at time.Time) bool {
	return a.beat.IsZero() || at.Sub(a.beat) >= ui.ProgressInterval
}

func (a *agent) finished() bool { return a.state == agentDone || a.state == agentDegraded }

func clock(d time.Duration) string {
	sec := int(max(d, 0).Seconds())
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}
