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
		last  string
		log   string
		kind  string
	}{
		{name: "started", ev: pipeline.Event{Kind: pipeline.EventAgentStarted, Text: "bugs"}, state: agentRunning, last: "started [bugs]", log: "started [bugs]"},
		{name: "started with no lenses", ev: pipeline.Event{Kind: pipeline.EventAgentStarted}, state: agentRunning, last: "started", log: "started"},
		{name: "activity", ev: pipeline.Event{Kind: pipeline.EventAgentActivity, Text: "reading"}, state: agentRunning, last: "reading", log: "reading"},
		{name: "state", ev: pipeline.Event{Kind: pipeline.EventAgentState, Text: "model: x"}, state: agentRunning, last: "model: x", log: "model: x"},
		{name: "progress", ev: pipeline.Event{Kind: pipeline.EventAgentProgress, Text: "Bash ls"}, state: agentRunning, last: "Bash ls", log: "Bash ls", kind: entryTool},
		{name: "done", ev: pipeline.Event{Kind: pipeline.EventAgentDone, Text: "3 findings"}, state: agentDone, last: "done, 3 findings", log: "done, 3 findings"},
		{name: "retried", ev: pipeline.Event{Kind: pipeline.EventAgentRetried, Text: "stalled"}, state: agentRetrying, last: "retrying: stalled", log: "retrying: stalled"},
		{name: "degraded", ev: pipeline.Event{Kind: pipeline.EventAgentDegraded, Text: "stalled"}, state: agentDegraded, last: "degraded: stalled", log: "degraded: stalled"},
		{name: "rate limit", ev: pipeline.Event{Kind: pipeline.EventRateLimit, Text: "wait"}, state: agentLimited, last: "rate limited: wait", log: "rate limited: wait"},
		{name: "findings", ev: pipeline.Event{Kind: pipeline.EventFindings, Findings: make([]finding.Finding, 2)}, state: agentWaiting, last: "2 findings emitted"},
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
			assert.Equal(t, tt.last, r.agents[0].last)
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
	assert.Equal(t, "six", r.agents[0].last)
	assert.Len(t, r.agents[0].marks, 7)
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
		assert.Equal(t, 5, r.found)
		r.feed(lines(t, synthesis, found("synthesis", 4)))
		assert.Equal(t, 4, r.found)
	})

	t.Run("no launch record", func(t *testing.T) {
		r := &run{}
		r.feed(lines(t, find, found("bugs", 3), found("impl", 2)))
		assert.Equal(t, 5, r.found)
		r.feed(lines(t, synthesis, found("synthesis", 4)))
		assert.Equal(t, 4, r.found)
		assert.Equal(t, "c-"+prompt.DerivedSpec("synthesis").Color, r.find("synthesis").class)
	})
}

func TestRun_log(t *testing.T) {
	r := &run{}
	say := func(agent, text string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: agent, Text: text, At: start}
	}
	r.feed(lines(t, say("a", "1"), say("b", "2"), say("a", "3")))

	assert.Len(t, r.log("", 0), 3)
	assert.Len(t, r.log("", 2), 1)
	assert.Empty(t, r.log("", 99))
	assert.Len(t, r.log("a", 0), 2)
	assert.Len(t, r.log("a", 1), 1)
}

func TestRun_board(t *testing.T) {
	at := func(sec int) time.Time { return start.Add(time.Duration(sec) * time.Second) }
	r := &run{}
	r.feed(lines(t,
		pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: at(0)},
		pipeline.Event{Kind: pipeline.EventAgentStarted, Agent: "a", At: at(0)},
		pipeline.Event{Kind: pipeline.EventAgentStarted, Agent: "b", At: at(10)},
		pipeline.Event{Kind: pipeline.EventAgentActivity, Agent: "a", Text: "x", At: at(20)},
		pipeline.Event{Kind: pipeline.EventAgentDone, Agent: "a", At: at(50)},
		pipeline.Event{Kind: pipeline.EventStage, Stage: "verify", At: at(50)},
	))

	b := r.board(at(100))
	require.Len(t, b.Rows, 2)
	assert.Equal(t, "0:50", b.Rows[0].Time)
	assert.InDelta(t, 500, b.Rows[0].Width, 0.1)
	assert.Equal(t, "M200 3v14", b.Rows[0].Marks)
	assert.Equal(t, "1:30", b.Rows[1].Time, "a silent running agent keeps getting longer")
	assert.InDelta(t, 100, b.Rows[1].X, 0.1)
	assert.InDelta(t, 900, b.Rows[1].Width, 0.1)
	assert.Equal(t, agentRunning, b.Rows[1].State)
	assert.Equal(t, "M500 0v20", b.Edges)
	assert.Equal(t, []stageLabel{{Name: "find", X: "0.0%"}, {Name: "verify", X: "50.0%"}}, b.Stages)

	r.over = true
	b = r.board(at(100))
	assert.Equal(t, "0:40", b.Rows[1].Time, "a final round is measured to its newest event")
	assert.Equal(t, agentStopped, b.Rows[1].State)
	assert.Equal(t, agentDone, b.Rows[0].State)
	assert.Equal(t, "90.0%", b.Stages[1].X, "a label at the edge moves left to fit")
	assert.Equal(t, "0:50", clock(r.elapsed(at(100))))

	assert.Empty(t, (&run{}).board(at(0)).Rows)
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
