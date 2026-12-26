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
		log   string
		kind  string
	}{
		{name: "started", ev: pipeline.Event{Kind: pipeline.EventAgentStarted, Text: "bugs"}, state: agentRunning, log: "started [bugs]"},
		{name: "started with no lenses", ev: pipeline.Event{Kind: pipeline.EventAgentStarted}, state: agentRunning, log: "started"},
		{name: "activity", ev: pipeline.Event{Kind: pipeline.EventAgentActivity, Text: "reading"}, state: agentRunning, log: "reading"},
		{name: "state", ev: pipeline.Event{Kind: pipeline.EventAgentState, Text: "model: x"}, state: agentRunning, log: "model: x"},
		{name: "progress", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "Bash ls"}, state: agentRunning, log: "Bash ls", kind: entryTool},
		{name: "progress of the process itself", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "exit 1"}, state: agentWaiting, log: "exit 1", kind: entryTool},
		{name: "done", ev: pipeline.Event{Kind: pipeline.EventAgentDone, Text: "3 findings"}, state: agentDone, log: "done, 3 findings"},
		{name: "retried", ev: pipeline.Event{Kind: pipeline.EventAgentRetried, Text: "stalled"}, state: agentRetrying, log: "retrying: stalled"},
		{name: "degraded", ev: pipeline.Event{Kind: pipeline.EventAgentDegraded, Text: "stalled"}, state: agentDegraded, log: "degraded: stalled"},
		{name: "rate limit", ev: pipeline.Event{Kind: pipeline.EventRateLimit, Text: "wait"}, state: agentLimited, log: "rate limited: wait"},
		{name: "findings", ev: pipeline.Event{Kind: pipeline.EventFindings, Findings: make([]finding.Finding, 2)}, state: agentWaiting},
		{name: "dropped", ev: pipeline.Event{Kind: pipeline.EventDropped, Text: "dropped 1"}, state: agentWaiting, log: "dropped 1"},
		{name: "unknown kind", ev: pipeline.Event{Kind: "brand_new", Text: "x"}, state: agentWaiting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{}
			tt.ev.Agent, tt.ev.At = "bugs", start
			r.feed(lines(t, tt.ev))

			require.Len(t, r.agents, 1)
			assert.Equal(t, tt.state, r.agents[0].state)
			if tt.log == "" {
				assert.Empty(t, r.entries)
				return
			}
			require.Len(t, r.entries, 1)
			assert.Equal(t, entry{At: start, Agent: "bugs", Class: r.agents[0].class, Kind: tt.kind, Text: tt.log}, r.entries[0])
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
	assert.Equal(t, entry{At: start, Kind: entryStage, Text: "find"}, r.entries[1])
	assert.Equal(t, entry{At: start, Kind: entryStage, Text: "canceled during find: interrupt"}, r.entries[2])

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
	assert.Equal(t, "verify", r.entries[2].Text)
}

func TestRun_apply_toolCallsEarnALineAfterSilence(t *testing.T) {
	r := &run{}
	call := func(sec int, text string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentProgress, Agent: "bugs", Text: text, At: start.Add(time.Duration(sec) * time.Second)}
	}
	said := call(12, "found it")
	said.Kind = pipeline.EventAgentActivity
	r.feed(lines(t, call(0, "one"), call(5, "two"), call(9, "three"), call(11, "four"), said, call(21, "five"), call(22, "six")))

	texts := make([]string, 0, len(r.entries))
	for _, e := range r.entries {
		texts = append(texts, e.Text)
	}
	assert.Equal(t, []string{"one", "four", "found it", "six"}, texts)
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
	merge := r.lanes(1, drawn{}, start)
	require.Len(t, merge, 1)
	assert.Empty(t, merge[0].Runner)
}

func TestRun_log(t *testing.T) {
	r := &run{}
	say := func(agent, text string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: agent, Text: text, At: start}
	}
	r.feed(lines(t, say("a", "1"), say("b", "2"), say("a", "3")))

	assert.Len(t, r.log(0), 3)
	assert.Len(t, r.log(2), 1)
	assert.Empty(t, r.log(99))
}

func TestRun_note(t *testing.T) {
	say := func(sec int, kind pipeline.EventKind, text string) pipeline.Event {
		return pipeline.Event{Kind: kind, Agent: "bugs", Text: text, At: start.Add(time.Duration(sec) * time.Second)}
	}
	type said struct {
		text  string
		calls []string
	}
	tests := []struct {
		name string
		evs  []pipeline.Event
		past []said
		open *said
	}{
		{name: "calls go under what was said before them", evs: []pipeline.Event{say(0, pipeline.EventAgentStarted, ""),
			say(1, pipeline.EventAgentActivity, "reading"), say(2, pipeline.EventAgentProgress, "Bash ls"),
			say(3, pipeline.EventAgentProgress, "Read a.go"), say(4, pipeline.EventAgentActivity, "checking")},
			past: []said{{text: "reading", calls: []string{"Bash ls", "Read a.go"}}}, open: &said{text: "checking"}},
		{name: "calls before anything was said", evs: []pipeline.Event{say(0, pipeline.EventAgentStarted, ""),
			say(1, pipeline.EventAgentProgress, "Bash ls")}, open: &said{text: "Started", calls: []string{"Bash ls"}}},
		{name: "what the process reports about itself is no call", evs: []pipeline.Event{say(0, pipeline.EventAgentActivity, "reading"),
			say(1, pipeline.EventAgentProgress, "answering"), say(2, pipeline.EventAgentProgress, "exit 1"),
			say(3, pipeline.EventAgentProgress, "exit -1"), say(4, pipeline.EventAgentProgress, ""),
			say(5, pipeline.EventAgentProgress, "exit 1 | cat")},
			open: &said{text: "reading", calls: []string{"exit 1 | cat"}}},
		{name: "the end closes the note", evs: []pipeline.Event{say(0, pipeline.EventAgentActivity, "reading"),
			say(1, pipeline.EventAgentDone, "2 findings")}, past: []said{{text: "reading"}}},
		{name: "a retry stays in the history", evs: []pipeline.Event{say(0, pipeline.EventAgentActivity, "reading"),
			say(1, pipeline.EventAgentRetried, "stalled"), say(2, pipeline.EventRateLimit, "wait"), say(3, pipeline.EventAgentProgress, "Bash ls")},
			past: []said{{text: "reading"}, {text: "Retrying: stalled"}, {text: "Rate limited: wait"}},
			open: &said{text: "Working again", calls: []string{"Bash ls"}}},
		{name: "what a process prints as it starts is left out", evs: []pipeline.Event{say(0, pipeline.EventAgentStarted, ""),
			say(1, pipeline.EventAgentState, "model: x"), say(1, pipeline.EventAgentState, "sandbox: read-only"),
			say(1, pipeline.EventAgentState, "reasoning effort: high"), say(1, pipeline.EventAgentState, "idle timeout: 3m0s"),
			say(2, pipeline.EventAgentActivity, "reading")}, open: &said{text: "reading"}},
		{name: "a process started again ends the retry", evs: []pipeline.Event{say(0, pipeline.EventAgentRetried, "stalled"),
			say(1, pipeline.EventAgentState, "model: x"), say(2, pipeline.EventAgentState, "sandbox: y")},
			past: []said{{text: "Retrying: stalled"}}, open: &said{text: "Working again"}},
		{name: "a provider's wait is shown before anything was said", evs: []pipeline.Event{say(0, pipeline.EventAgentStarted, ""),
			say(1, pipeline.EventAgentState, "retrying (attempt 2) in 30s: Rate limit exceeded")},
			open: &said{text: "retrying (attempt 2) in 30s: Rate limit exceeded"}},
		{name: "a provider's wait right after a retry", evs: []pipeline.Event{say(0, pipeline.EventAgentRetried, "stalled"),
			say(1, pipeline.EventAgentState, "retrying (attempt 2) in 30s: Rate limit exceeded")},
			past: []said{{text: "Retrying: stalled"}}, open: &said{text: "retrying (attempt 2) in 30s: Rate limit exceeded"}},
		{name: "a refused call is shown", evs: []pipeline.Event{say(0, pipeline.EventAgentStarted, ""),
			say(1, pipeline.EventAgentProgress, "Bash rm"), say(2, pipeline.EventAgentState, "tool refused: Bash")},
			past: []said{{text: "Started", calls: []string{"Bash rm"}}}, open: &said{text: "tool refused: Bash"}},
		{name: "dropped findings outlive the end", evs: []pipeline.Event{say(0, pipeline.EventDropped, "dropped 1"),
			say(0, pipeline.EventAgentDone, "2 findings")}, past: []said{{text: "dropped 1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{}
			r.feed(lines(t, tt.evs...))
			require.Len(t, r.agents, 1)
			past := make([]said, 0, len(r.past))
			ids := map[int]bool{}
			for _, n := range r.past {
				past = append(past, said{text: n.Text, calls: n.Calls})
				ids[n.ID] = true
			}
			assert.Equal(t, append([]said{}, tt.past...), past)
			assert.Len(t, ids, len(r.past))
			if tt.open == nil {
				assert.Nil(t, r.agents[0].open)
				return
			}
			require.NotNil(t, r.agents[0].open)
			open := said{text: r.agents[0].open.Text, calls: r.agents[0].open.Calls}
			assert.Equal(t, *tt.open, open)
		})
	}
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
