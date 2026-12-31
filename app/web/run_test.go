package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/prompt"
)

var start = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestRun_apply(t *testing.T) {
	tests := []struct {
		name  string
		ev    pipeline.Event
		state string
		log   entry
	}{
		{name: "started", ev: pipeline.Event{Kind: pipeline.EventAgentStarted, Text: "bugs"}, state: agentRunning, log: entry{Text: "started, bugs"}},
		{name: "started with no lenses", ev: pipeline.Event{Kind: pipeline.EventAgentStarted}, state: agentRunning, log: entry{Text: "started"}},
		{name: "activity", ev: pipeline.Event{Kind: pipeline.EventAgentActivity, Text: "reading"}, state: agentRunning, log: entry{Text: "reading"}},
		{name: "state", ev: pipeline.Event{Kind: pipeline.EventAgentState, Text: "tool refused: Bash"}, state: agentRunning,
			log: entry{Text: "tool refused: Bash"}},
		{name: "a setting of the process", ev: pipeline.Event{Kind: pipeline.EventAgentState, Text: "model: x"}, state: agentRunning},
		{name: "command", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "Bash ls"}, state: agentRunning,
			log: entry{Kind: entryCommand, Text: "ls", Full: "Bash ls"}},
		{name: "command in another directory", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "Bash cd /repo/x && git diff"},
			state: agentRunning, log: entry{Kind: entryCommand, Text: "git diff", Full: "Bash cd /repo/x && git diff"}},
		{name: "only a change of directory", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "Bash cd /repo/x"},
			state: agentRunning, log: entry{Kind: entryCommand, Text: "cd /repo/x", Full: "Bash cd /repo/x"}},
		{name: "a command that begins like an exit code", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "exit 1 | cat"},
			state: agentRunning, log: entry{Kind: entryCommand, Text: "exit 1 | cat", Full: "exit 1 | cat"}},
		{name: "answering", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "answering"}, state: agentWaiting},
		{name: "exit code", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "exit -1"}, state: agentWaiting},
		{name: "empty progress", ev: pipeline.Event{Kind: pipeline.EventAgentProgress}, state: agentWaiting},
		{name: "done", ev: pipeline.Event{Kind: pipeline.EventAgentDone, Text: "0 findings"}, state: agentDone,
			log: entry{Kind: entryResult, Text: "Found nothing"}},
		{name: "retried", ev: pipeline.Event{Kind: pipeline.EventAgentRetried, Text: "stalled"}, state: agentRetrying, log: entry{Text: "retrying: stalled"}},
		{name: "degraded", ev: pipeline.Event{Kind: pipeline.EventAgentDegraded, Text: "stalled"}, state: agentDegraded,
			log: entry{Kind: entryResult, Text: "failed: stalled"}},
		{name: "rate limit", ev: pipeline.Event{Kind: pipeline.EventRateLimit, Text: "wait"}, state: agentLimited, log: entry{Text: "rate limited: wait"}},
		{name: "findings", ev: pipeline.Event{Kind: pipeline.EventFindings, Findings: make([]finding.Finding, 2)}, state: agentWaiting},
		{name: "dropped", ev: pipeline.Event{Kind: pipeline.EventDropped, Text: "dropped 1"}, state: agentWaiting, log: entry{Text: "dropped 1"}},
		{name: "unknown kind", ev: pipeline.Event{Kind: "brand_new", Text: "x"}, state: agentWaiting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{}
			tt.ev.Agent, tt.ev.At = "bugs", at(65)
			r.feed(lines(t, pipeline.Event{Kind: "opening", At: start}, tt.ev))

			require.Len(t, r.agents, 1)
			assert.Equal(t, tt.state, r.agents[0].state)
			if tt.log.Text == "" {
				assert.Empty(t, r.entries)
				return
			}
			tt.log.Time, tt.log.Agent, tt.log.Class = "1:05", "bugs", r.agents[0].class
			assert.Equal(t, []entry{tt.log}, r.entries)
		})
	}
}

func TestRun_apply_runEvents(t *testing.T) {
	r := &run{}
	r.feed(lines(t,
		pipeline.Event{Kind: pipeline.EventResolved, At: start, Launch: &pipeline.Launch{
			Task: "pr-1", Run: "01", Profile: pipeline.LaunchPrompt{Name: "focused"},
			Agents: []pipeline.LaunchAgent{{Name: "bugs", Color: "6"}, {Name: "impl", Color: "#FF8800"}, {Name: "docs", Color: "red;}"}},
		}},
		pipeline.Event{Kind: pipeline.EventResolved, At: start},
		pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: start},
		pipeline.Event{Kind: pipeline.EventRunCanceled, Stage: "find", Text: "interrupt", At: start},
	))

	require.Len(t, r.entries, 3)
	assert.Contains(t, strings.Join(r.entries[0].Launch[0], ""), "pr-1/01")
	assert.Equal(t, entry{Time: "0:00", Kind: entryStage, Text: "looking for problems"}, r.entries[1])
	assert.Equal(t, entry{Time: "0:00", Kind: entryStage, Text: "canceled during find: interrupt"}, r.entries[2])

	require.Len(t, r.agents, 3)
	assert.Equal(t, "c-6", r.agents[0].class)
	assert.Equal(t, "c-ff8800", r.agents[1].class)
	assert.Equal(t, "c-"+prompt.DerivedSpec("docs").Color, r.agents[2].class)
	assert.Equal(t, agentWaiting, r.agents[0].state)
	assert.Equal(t, ".c-ff8800{color:#ff8800}", string(r.styles()))
}

func TestRun_feed_undecodableLine(t *testing.T) {
	r := &run{}
	r.feed([]byte("{\"kind\":\"stage\",\"stage\":\"find\"}\nnot json\n\n{\"kind\":\"stage\",\"stage\":\"verify\"}\n"))
	require.Len(t, r.entries, 3)
	assert.Contains(t, r.entries[1].Text, "unreadable event: ")
	assert.Equal(t, "checking each finding against the code", r.entries[2].Text)
}

func TestRun_count(t *testing.T) {
	found := func(agent string, n int) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventFindings, Agent: agent, At: start, Findings: make([]finding.Finding, n)}
	}
	find := pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: start}
	synthesis := pipeline.Event{Kind: pipeline.EventStage, Stage: "synthesis", At: start}

	t.Run("roster from the launch record", func(t *testing.T) {
		r := &run{}
		r.feed(lines(t, pipeline.Event{Kind: pipeline.EventResolved, At: start,
			Launch: &pipeline.Launch{Agents: []pipeline.LaunchAgent{{Name: "bugs"}, {Name: "impl"}}}}, find, found("bugs", 3), found("impl", 2)))
		assert.Len(t, r.found, 5)
		r.feed(lines(t, synthesis, found("synthesis", 4)))
		assert.Len(t, r.found, 4)
	})

	t.Run("no launch record", func(t *testing.T) {
		r := &run{}
		r.feed(lines(t, find, found("bugs", 3), found("impl", 2)))
		assert.Len(t, r.found, 5)
		r.feed(lines(t, synthesis, found("synthesis", 4)))
		assert.Len(t, r.found, 4)
		assert.Equal(t, "c-"+prompt.DerivedSpec("synthesis").Color, r.find("synthesis", false).class)
	})
}

func TestRun_agent_finderNamedLikeAStage(t *testing.T) {
	r := &run{}
	r.feed(lines(t, launch(pipeline.LaunchAgent{Name: "synthesis", Runner: "codex"}, pipeline.LaunchAgent{Name: "bugs"}),
		pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: start},
		pipeline.Event{Kind: pipeline.EventAgentDegraded, Agent: "synthesis", Text: "stalled", At: start},
		pipeline.Event{Kind: pipeline.EventFindings, Agent: "bugs", Findings: make([]finding.Finding, 3), At: start},
		pipeline.Event{Kind: pipeline.EventStage, Stage: "synthesis", At: start},
		pipeline.Event{Kind: pipeline.EventAgentStarted, Agent: "synthesis", At: start},
		pipeline.Event{Kind: pipeline.EventFindings, Agent: "synthesis", Findings: make([]finding.Finding, 2), At: start}))

	assert.Equal(t, agentDegraded, r.find("synthesis", true).state)
	assert.Equal(t, agentRunning, r.find("synthesis", false).state)
	assert.Len(t, r.found, 2)
	assert.Len(t, r.rows(1, start), 1)
}

func TestRun_log(t *testing.T) {
	r := &run{}
	say := func(agent, text string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: agent, Text: text, At: start}
	}
	r.feed(lines(t, say("a", "1"), say("b", "2"), say("a", "3")))

	require.Len(t, r.log(0), 3)
	assert.Equal(t, "3", r.log(0)[0].Text, "newest first")
	assert.Len(t, r.log(2), 1)
	assert.Empty(t, r.log(99))
	assert.Len(t, r.log(-1), 3)
	assert.Equal(t, "1", r.entries[0].Text, "the run keeps its own order")
}

func lines(t *testing.T, evs ...pipeline.Event) []byte {
	t.Helper()
	out := []byte{}
	for _, ev := range evs {
		data, err := json.Marshal(ev)
		require.NoError(t, err)
		out = append(append(out, data...), '\n')
	}
	return out
}
