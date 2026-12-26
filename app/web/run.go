package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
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

	// the stages as the pipeline names them in the archive
	stageFind      = "find"
	stageSynthesis = "synthesis"
	stageVerify    = "verify"
)

var (
	hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	// progress an executor reports about the process itself, which is no tool call
	processStatus = regexp.MustCompile(`^(answering|exit -?\d+)$`)
	// what an executor reports of its own settings as the process starts
	processSetting = regexp.MustCompile(`^(model|sandbox|reasoning effort|idle timeout): `)
)

type run struct {
	roots   ui.DisplayRoots
	launch  *pipeline.Launch
	agents  []*agent
	entries []entry
	stages  []stage
	notes   int    // how many were opened
	past    []note // every note that can no longer change, in the order they were closed
	found   []raisedFinding
	first   time.Time
	last    time.Time
	// canceled is why and where the run was canceled, empty for one that was not
	canceled string
	over     bool // the round is final, so the newest event ends every clock
	broken   bool // it is final without a report
}

// raisedFinding keeps the process beside the finding, since sources are not merged before synthesis.
type raisedFinding struct {
	finding.Finding
	agent *agent
}

type stage struct {
	name string
	at   time.Time
}

// agent is one process: a roster agent, a stage or a verify group.
type agent struct {
	name     string
	class    string
	hex      string // set when the class is not one of the static palette's
	rostered bool
	stage    int // index into run.stages, where a roster agent always belongs to the first
	state    string
	result   string // how it finished or why it failed, in the event's own words
	scope    string // what it was started on, its lenses or the directories it verifies
	found    []finding.Finding
	open     *note
	started  time.Time
	updated  time.Time
	beat     time.Time
	pending  string
}

// note is one thing an agent said and the tool calls that followed it.
type note struct {
	ID    int // stays with the note when it closes, so a list opened in it can be opened again
	At    time.Time
	Text  string
	Calls []string
	agent *agent
	halt  bool // a retry or a rate limit, which no tool call belongs to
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

// apply folds one event in. A new pipeline.EventKind needs a case here, or one in agent.track for the log
// and one in note for the columns.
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
		r.canceled = "canceled during " + ev.Stage + ": " + ev.Text
		r.entries = append(r.entries, entry{At: ev.At, Kind: entryStage, Text: r.canceled})
		return
	default:
	}
	if ev.Agent == "" {
		return
	}

	a := r.agent(ev.Agent)
	text, kind := a.track(ev), ""
	r.note(a, ev)
	if ev.Kind == pipeline.EventFindings {
		r.count(a, ev)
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
func (r *run) count(a *agent, ev pipeline.Event) {
	a.found = append([]finding.Finding{}, ev.Findings...) // never nil, or a merge that left none looks unfinished
	if !a.rostered {
		r.found = nil
	}
	for _, f := range ev.Findings {
		r.found = append(r.found, raisedFinding{Finding: f, agent: a})
	}
}

// note groups what an agent does under the last thing it said. Only the open note changes, so a page
// that has the closed ones never needs them again.
func (r *run) note(a *agent, ev pipeline.Event) {
	switch ev.Kind {
	case pipeline.EventAgentActivity, pipeline.EventDropped:
		r.closeNote(a)
		a.open = r.newNote(a, ev.At, ev.Text)
	case pipeline.EventAgentState:
		// a setting says only that the process is up
		if !processSetting.MatchString(ev.Text) {
			r.closeNote(a)
			a.open = r.newNote(a, ev.At, ev.Text)
			return
		}
		if a.open != nil && a.open.halt {
			r.resume(a, ev.At)
		}
	case pipeline.EventAgentProgress:
		if ev.Text == "" || processStatus.MatchString(ev.Text) {
			return
		}
		if a.open == nil {
			a.open = r.newNote(a, a.started, "Started")
		}
		if a.open.halt {
			r.resume(a, ev.At)
		}
		a.open.Calls = append(a.open.Calls, ev.Text)
	case pipeline.EventAgentRetried, pipeline.EventRateLimit:
		title := map[string]string{agentRetrying: "Retrying: ", agentLimited: "Rate limited: "}[a.state]
		r.closeNote(a)
		a.open = r.newNote(a, ev.At, title+ev.Text)
		a.open.halt = true
	case pipeline.EventAgentDone, pipeline.EventAgentDegraded:
		r.closeNote(a)
	default:
	}
}

// resume ends a retry or a rate limit with a note for what the agent does before it says something.
func (r *run) resume(a *agent, at time.Time) {
	r.closeNote(a)
	a.open = r.newNote(a, at, "Working again")
}

func (r *run) newNote(a *agent, at time.Time, text string) *note {
	r.notes++
	return &note{ID: r.notes, At: at, Text: text, agent: a}
}

func (r *run) closeNote(a *agent) {
	if a.open != nil {
		r.past = append(r.past, *a.open)
		a.open = nil
	}
}

// agent returns the process an event names, adding one the launch record does not have. A round with no
// launch record has no roster to ask, so there it is whoever appeared before the second stage.
func (r *run) agent(name string) *agent {
	finder := len(r.stages) <= 1
	if a := r.find(name, finder); a != nil {
		return a
	}
	a := r.add(name, "")
	a.rostered = r.launch == nil && finder
	return a
}

// find looks a process up without adding one, since a report may name a source the events never did. A
// roster may name an agent like a later stage, so the finders are told apart from what runs after them.
func (r *run) find(name string, finder bool) *agent {
	for _, a := range r.agents {
		if a.name == name && (a.stage == 0) == finder {
			return a
		}
	}
	return nil
}

// add opens a row. The color is untrusted: anything that is neither a palette index nor #RRGGBB gets
// the color derived from the name.
func (r *run) add(name, color string) *agent {
	a := &agent{name: name, state: agentWaiting, stage: max(len(r.stages)-1, 0)}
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

// log returns the entries after the first n.
func (r *run) log(after int) []entry { return r.entries[min(after, len(r.entries)):] }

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

// track folds the event into the agent and returns its log line. The texts are those of the TUI, and an
// unknown kind returns nothing.
func (a *agent) track(ev pipeline.Event) string {
	if a.started.IsZero() {
		a.started = ev.At
	}
	if ev.At.After(a.updated) {
		a.updated = ev.At
	}

	switch ev.Kind {
	case pipeline.EventAgentStarted:
		a.state, a.started, a.scope = agentRunning, ev.At, ev.Text
		if ev.Text == "" {
			return "started"
		}
		return "started [" + ev.Text + "]"
	case pipeline.EventAgentActivity, pipeline.EventAgentState:
		a.state = agentRunning
		return ev.Text
	case pipeline.EventAgentProgress:
		if !processStatus.MatchString(ev.Text) {
			a.state = agentRunning
		}
	case pipeline.EventAgentDone:
		a.state, a.result = agentDone, ev.Text
		if ev.Text == "" {
			return "done"
		}
		return "done, " + ev.Text
	case pipeline.EventAgentRetried:
		a.state = agentRetrying
		return "retrying: " + ev.Text
	case pipeline.EventAgentDegraded:
		a.state, a.result = agentDegraded, ev.Text
		return "degraded: " + ev.Text
	case pipeline.EventDropped:
		return ev.Text
	case pipeline.EventRateLimit:
		a.state = agentLimited
		return "rate limited: " + ev.Text
	default:
	}
	return ""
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
