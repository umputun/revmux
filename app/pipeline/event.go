package pipeline

import (
	"time"

	"github.com/umputun/revmux/app/finding"
)

// eventBuffer is how many events the channel holds before emit starts dropping. A blocked renderer
// must never stall the pipeline, and a dropped event is a cosmetic gap while the archive keeps the
// complete record.
const eventBuffer = 256

// EventKind names what an Event reports. A new kind needs a case in app/revmux/progress.go, in the TUI
// and in app/web, or it is silently invisible in one of the three renderers.
type EventKind string

// Event kinds. There is deliberately no pipeline-complete kind: completion must not be droppable, so
// package main signals it to the TUI directly once Run has returned.
const (
	EventAgentStarted EventKind = "agent_started"

	// EventAgentActivity is what a model said — durable, worth a scrollback line.
	// EventAgentProgress is what it is doing right now — a tool name, transient, worth only a status
	// cell that the next one overwrites. Keeping them apart is what stops a review agent's tool calls
	// from burying its reasoning; see app/executor/stream.go.
	EventAgentActivity EventKind = "agent_activity"
	EventAgentProgress EventKind = "agent_progress"

	EventAgentState    EventKind = "agent_state"
	EventAgentDone     EventKind = "agent_done"
	EventAgentRetried  EventKind = "agent_retried"
	EventAgentDegraded EventKind = "agent_degraded"
	EventFindings      EventKind = "findings"
	EventDropped       EventKind = "dropped"
	EventStage         EventKind = "stage"
	EventRateLimit     EventKind = "rate_limit"

	// EventRunCanceled ends a run whose context was canceled. Stage names the stage it was observed
	// after, and Text the cause, which names the signal when one canceled it.
	EventRunCanceled EventKind = "run_canceled"

	// EventResolved opens a run with what it resolved, carried on Event.Launch.
	EventResolved EventKind = "resolved"
)

// Event is one thing that happened during a run. Agent names the process it came from so a renderer
// routes on the name rather than inferring an owner from the text.
//
// Findings travels on the event because the TUI's combined view has to show findings as they are
// emitted and no other transport reaches it. A verify group's started event carries the findings it
// checks, and its done or degraded event the same ones with their verdicts, rejected ones included.
type Event struct {
	Kind     EventKind         `json:"kind"`
	Agent    string            `json:"agent,omitempty"`
	Stage    string            `json:"stage,omitempty"`
	Text     string            `json:"text,omitempty"`
	Findings []finding.Finding `json:"findings,omitempty"`
	Launch   *Launch           `json:"launch,omitempty"`
	At       time.Time         `json:"at"`
}

// Launch is what a run resolved before its first stage: the round, the profile and the stage prompts with
// the layer that won each, the roster, and every roster lens a disk layer supplied. It reaches the event
// archive at the top of the run, so a round whose manifest stays empty still records it.
type Launch struct {
	Task    string         `json:"task"`
	Run     string         `json:"run"`
	Profile LaunchPrompt   `json:"profile"`
	Stages  []LaunchPrompt `json:"stages"`
	Agents  []LaunchAgent  `json:"agents"`
	Lenses  []LaunchPrompt `json:"lenses,omitempty"`
}

// LaunchPrompt is one prompt file and the layer that won it. Runner is set for a stage only and comes
// from the profile's resolution, not the file: a profile can move a stage to another binary while its
// prompt stays embedded, and a skipped stage has none.
type LaunchPrompt struct {
	Name    string `json:"name"`
	Runner  string `json:"runner,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
	Layer   string `json:"layer,omitempty"`
	Source  string `json:"source,omitempty"`
}

// LaunchAgent is one roster entry as it will run. Color is the resolved prompt.AgentSpec.Color, recorded
// so a reader of events.jsonl alone shows the agent in the color the live renderers gave it.
type LaunchAgent struct {
	Name   string   `json:"name"`
	Runner string   `json:"runner"`
	Lenses []string `json:"lenses"`
	Color  string   `json:"color,omitempty"`
}
