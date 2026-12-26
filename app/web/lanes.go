package web

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/prompt"
)

// quietAfter is how long a running agent goes without an event before its lane says so. It marks silence
// and not a stall, which only the review's own watchdog decides.
const quietAfter = 20 * time.Second

const (
	stepWaiting = "waiting"
	stepRunning = "running"
	stepDone    = "done"
	stepStopped = "stopped" // the run ended in this stage
)

// stageTitles are the reader's words for the pipeline's stage names.
var stageTitles = map[string]string{stageFind: "Find", stageSynthesis: "Merge", stageVerify: "Verify"}

// step is one stage in the page's header.
type step struct {
	Name, Title, State, Time, Figure string
	Failed                           int
	URL                              string // empty until the stage has started
	Current                          bool
}

// lane is one agent's column: what it does now, and what it did before that.
type lane struct {
	ID, Name, Class, State, Time, Runner string

	Now    string
	Aside  string // what a silence or an end does to Now
	Open   *note  // the note in Now, set while it can still get tool calls
	Raised []finding.Finding
	Past   []note // newest first
}

// drawn is what a page that asks for more already has.
type drawn struct {
	lanes int
	notes int // closed notes of the whole run
}

// lanes returns the columns of one stage, in an order that only grows. Those the page has carry only the
// notes closed since.
func (r *run) lanes(stage int, has drawn, now time.Time) []lane {
	now = r.until(now)
	out := []lane{}
	for i, a := range r.agents {
		if a.stage != stage {
			continue
		}
		ln := lane{ID: fmt.Sprintf("lane-%d", i), Name: a.name, Class: a.class, State: a.state, Runner: r.runner(a)}
		if !a.rostered {
			ln.Name = r.stageTitle(a.name)
		}
		if r.over && !a.finished() {
			ln.State = agentStopped
		}
		if !a.started.IsZero() {
			end := now
			if a.finished() {
				end = a.updated
			}
			ln.Time = clock(end.Sub(a.started))
		}
		a.describe(&ln, now)
		since := has.notes
		if len(out) >= has.lanes {
			since = 0
		}
		for _, n := range slices.Backward(r.past[min(since, len(r.past)):]) {
			if n.agent == a {
				ln.Past = append(ln.Past, n)
			}
		}
		out = append(out, ln)
	}
	return out
}

// describe fills in the top of the lane.
func (a *agent) describe(ln *lane, now time.Time) {
	if a.open != nil {
		// a copy, since a page is rendered after the lock that guards the run is released
		open := *a.open
		ln.Open, ln.Now = &open, open.Text
	}
	switch ln.State {
	case agentWaiting:
		ln.Now = "Waiting to start"
	case agentRunning, agentStopped:
		if a.open == nil {
			ln.Now = a.opening()
		}
		if ln.State == agentStopped {
			ln.Aside = "stopped when the review ended"
			return
		}
		if silent := now.Sub(a.updated); silent >= quietAfter {
			ln.Aside = "quiet for " + clock(silent)
		}
	case agentDegraded:
		ln.Now = "Failed: " + a.result
	case agentDone:
		ln.Now = a.result
		if a.rostered {
			ln.Now, ln.Raised = "Raised nothing", a.worstFirst()
			if n := len(a.found); n > 0 {
				ln.Now = fmt.Sprintf("Raised %d", n)
			}
		}
	}
}

// opening stands in for the first thing an agent says. A stage is started on a sentence and a finder on
// its lenses.
func (a *agent) opening() string {
	switch {
	case a.started.IsZero():
		return "Never started"
	case a.rostered || a.scope == "":
		return "Started"
	}
	return "Started on " + a.scope
}

// runner is what the agent runs on, as "claude opus, high". A verify group runs on its stage's runner.
func (r *run) runner(a *agent) string {
	if r.launch == nil {
		return ""
	}
	raw := ""
	for _, la := range r.launch.Agents {
		if la.Name == a.name && a.rostered {
			raw = la.Runner
		}
	}
	if raw == "" && a.stage < len(r.stages) {
		raw = r.launchStage(r.stages[a.stage].name).Runner
	}
	// a model id may carry colons of its own, so only an effort is split off
	if i := strings.LastIndex(raw, ":"); i >= 0 && slices.Contains(prompt.Efforts(), raw[i+1:]) {
		raw = raw[:i] + ", " + raw[i+1:]
	}
	return strings.Replace(raw, "/", " ", 1)
}

func (r *run) launchStage(name string) pipeline.LaunchPrompt {
	for _, st := range r.launch.Stages {
		if st.Name == name {
			return st
		}
	}
	return pipeline.LaunchPrompt{}
}

// steps lists the stages that started and those the launch record says are still to come.
func (r *run) steps(now time.Time) []step {
	now = r.until(now)
	out := make([]step, 0, len(stageTitles))
	for i, st := range r.stages {
		sp := step{Name: st.name, Title: r.stageTitle(st.name), State: stepDone}
		sp.Figure, sp.Failed = r.figure(i)
		end := now
		switch {
		case i < len(r.stages)-1:
			end = r.stages[i+1].at
		case !r.over:
			sp.State = stepRunning
		case r.broken:
			sp.State = stepStopped
		}
		sp.Time = clock(end.Sub(st.at))
		out = append(out, sp)
	}
	if r.launch == nil || r.over {
		return out
	}
	names := []string{stageFind}
	for _, st := range r.launch.Stages {
		if !st.Skipped {
			names = append(names, st.Name)
		}
	}
	for _, name := range names[min(len(r.stages), len(names)):] {
		out = append(out, step{Name: name, Title: r.stageTitle(name), State: stepWaiting})
	}
	return out
}

// figure sums a stage up: how many agents are through while it runs, what it left after, and how many failed.
func (r *run) figure(stage int) (text string, failed int) {
	total, done, raised := 0, 0, 0
	for _, a := range r.agents {
		if a.stage != stage {
			continue
		}
		total++
		raised += len(a.found)
		switch a.state {
		case agentDone:
			done++
		case agentDegraded:
			failed++
		}
	}
	switch {
	case total == 0:
	case done+failed < total && total > 1:
		text = fmt.Sprintf("%d of %d done", done, total)
	case done+failed == total && stage == 0:
		text = fmt.Sprintf("%d raised", raised)
	case done == total && r.stages[stage].name == stageSynthesis:
		text = fmt.Sprintf("%d left", raised)
	}
	return text, failed
}

func (a *agent) worstFirst() []finding.Finding {
	order := []finding.Severity{finding.Critical, finding.Major, finding.Minor}
	rank := func(f finding.Finding) int {
		if i := slices.Index(order, f.Severity); i >= 0 {
			return i
		}
		return len(order)
	}
	return slices.SortedStableFunc(slices.Values(a.found), func(x, y finding.Finding) int { return rank(x) - rank(y) })
}

func (r *run) stageTitle(name string) string {
	if title, ok := stageTitles[name]; ok {
		return title
	}
	return name
}
