package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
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
	entryStage   = "stage"
	entryCommand = "command"
	entryResult  = "result" // an agent handed over what it was started for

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
	// what claude's tool call puts before the command itself, which is the same in every line of a review
	commandPrefix = regexp.MustCompile(`^(?:Bash )?(?:cd \S+\s*(?:&&|;)\s*)?`)
)

type run struct {
	roots   ui.DisplayRoots
	launch  *pipeline.Launch
	agents  []*agent
	entries []entry
	stages  []stage
	found   []finding.Finding
	merged  bool // found is what the merge left
	first   time.Time
	last    time.Time
	// canceled is why and where the run was canceled, empty for one that was not
	canceled string
	over     bool // the round is final, so the newest event ends every clock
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
	said     string // the newest thing it said
	command  string // the newest command since then
	raised   int
	checks   []finding.Finding // a verify group's findings, with their verdicts once it is through
	started  time.Time
	updated  time.Time
}

// entry is one log line. Launch is set instead of Text on the block that opens the log.
type entry struct {
	Time   string // since the review started
	Agent  string
	Class  string
	Kind   string
	Text   string
	Full   string // the whole command when Text leaves a part of it out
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
			r.entries = append(r.entries, entry{Time: r.clock(r.last), Text: "unreadable event: " + err.Error()})
			continue
		}
		r.apply(ev)
	}
}

// apply folds one event in. A new pipeline.EventKind needs a case here or in agent.track, and one in line for
// the log.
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
		r.entries = append(r.entries, entry{Time: r.clock(ev.At), Kind: entryStage, Text: stageTitle(ev.Stage)})
		return
	case pipeline.EventResolved:
		if ev.Launch == nil {
			return
		}
		r.launch = ev.Launch
		for _, la := range ev.Launch.Agents {
			r.add(la.Name, la.Color).rostered = true
		}
		r.entries = append(r.entries, entry{Time: r.clock(ev.At), Launch: r.roots.Items(*ev.Launch)})
		return
	case pipeline.EventRunCanceled:
		r.canceled = "canceled during " + ev.Stage + ": " + ev.Text
		r.entries = append(r.entries, entry{Time: r.clock(ev.At), Kind: entryStage, Text: r.canceled})
		return
	default:
	}
	if ev.Agent == "" {
		return
	}

	a := r.agent(ev.Agent)
	a.track(ev)
	if ev.Kind == pipeline.EventFindings {
		r.count(a, ev)
	}
	if e := a.line(ev); e.Text != "" {
		e.Time, e.Agent, e.Class = r.clock(ev.At), a.label(), a.class
		r.entries = append(r.entries, e)
	}
}

// count folds a findings event into what the run has raised. A roster agent adds to it and a stage
// replaces it, since synthesis reports again what the finders already did.
func (r *run) count(a *agent, ev pipeline.Event) {
	a.raised = len(ev.Findings)
	if !a.rostered {
		r.found, r.merged = nil, true
	}
	r.found = append(r.found, undecided(ev.Findings)...)
}

// undecided drops the verdicts of findings no check has judged. No schema asks a finder or a merge for one,
// but a codex or opencode answer is not held to its schema.
func undecided(found []finding.Finding) []finding.Finding {
	out := slices.Clone(found)
	for i := range out {
		out[i].Verdict = ""
	}
	return out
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

// log returns the entries after the first n, newest first.
func (r *run) log(after int) []entry {
	out := slices.Clone(r.entries[min(max(after, 0), len(r.entries)):])
	slices.Reverse(out)
	return out
}

func (r *run) clock(at time.Time) string { return clock(at.Sub(r.first)) }

func (r *run) elapsed(now time.Time) time.Duration {
	if r.first.IsZero() {
		return 0
	}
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

// track folds the event into what the agent is at.
func (a *agent) track(ev pipeline.Event) {
	if a.started.IsZero() {
		a.started = ev.At
	}
	if ev.At.After(a.updated) {
		a.updated = ev.At
	}

	switch ev.Kind {
	case pipeline.EventAgentStarted:
		a.state, a.started, a.scope, a.checks = agentRunning, ev.At, ev.Text, undecided(ev.Findings)
	case pipeline.EventAgentActivity:
		a.state, a.said, a.command = agentRunning, ev.Text, ""
	case pipeline.EventAgentState:
		if processSetting.MatchString(ev.Text) {
			a.resume()
			return
		}
		a.state, a.said, a.command = agentRunning, ev.Text, ""
	case pipeline.EventAgentProgress:
		if ev.Text == "" || processStatus.MatchString(ev.Text) {
			return
		}
		a.resume()
		a.command = commandPrefix.ReplaceAllString(ev.Text, "")
	case pipeline.EventAgentDone, pipeline.EventAgentDegraded:
		a.state, a.result = agentDone, ev.Text
		if ev.Kind == pipeline.EventAgentDegraded {
			a.state = agentDegraded
		}
		if ev.Findings != nil {
			a.checks = ev.Findings
		}
	case pipeline.EventAgentRetried:
		a.state, a.said, a.command = agentRetrying, "Retrying: "+ev.Text, ""
	case pipeline.EventRateLimit:
		a.state, a.said, a.command = agentLimited, "Rate limited: "+ev.Text, ""
	default:
	}
}

// resume ends a retry or a rate limit for an agent that works again and has said nothing yet.
func (a *agent) resume() {
	if a.state == agentRetrying || a.state == agentLimited {
		a.said = "Working again"
	}
	a.state = agentRunning
}

// line is the event's log line, without text when it says nothing a reader would miss. The settings of a
// process are in the block that opens the log, and the event after an exit code says what became of it.
func (a *agent) line(ev pipeline.Event) entry {
	switch ev.Kind {
	case pipeline.EventAgentStarted:
		if ev.Text == "" {
			return entry{Text: "started"}
		}
		return entry{Text: "started, " + ev.Text}
	case pipeline.EventAgentActivity, pipeline.EventDropped:
		return entry{Text: ev.Text}
	case pipeline.EventAgentState:
		if !processSetting.MatchString(ev.Text) {
			return entry{Text: ev.Text}
		}
	case pipeline.EventAgentProgress:
		if !processStatus.MatchString(ev.Text) {
			return entry{Kind: entryCommand, Text: commandPrefix.ReplaceAllString(ev.Text, ""), Full: ev.Text}
		}
	case pipeline.EventAgentDone:
		return entry{Kind: entryResult, Text: a.outcome()}
	case pipeline.EventAgentRetried:
		return entry{Text: "retrying: " + ev.Text}
	case pipeline.EventAgentDegraded:
		return entry{Kind: entryResult, Text: "failed: " + ev.Text}
	case pipeline.EventRateLimit:
		return entry{Text: "rate limited: " + ev.Text}
	default:
	}
	return entry{}
}

// checker tells a verify group from the finders and from the merge.
func (a *agent) checker() bool { return !a.rostered && a.name != stageSynthesis }

// label names a check by all it covers, since the name of its group is shortened to one part. A single plain
// word is there whole, and alone it reads as "." or as the reviewer of that name.
func (a *agent) label() string {
	if a.checker() && strings.ContainsAny(a.scope, "/,") {
		return a.scope
	}
	return a.name
}

func (a *agent) finished() bool { return a.state == agentDone || a.state == agentDegraded }

func clock(d time.Duration) string {
	sec := int(max(d, 0).Seconds())
	return fmt.Sprintf("%d:%02d", sec/60, sec%60)
}
