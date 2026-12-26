package web

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
)

func at(sec int) time.Time { return start.Add(time.Duration(sec) * time.Second) }

func happened(sec int, kind pipeline.EventKind, agent, text string) pipeline.Event {
	return pipeline.Event{Kind: kind, Agent: agent, Text: text, At: at(sec)}
}

func TestRun_lanes(t *testing.T) {
	r := &run{}
	r.feed(lines(t, launch(pipeline.LaunchAgent{Name: "bugs", Runner: "claude/opus:high"}, pipeline.LaunchAgent{Name: "docs"}),
		pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: at(0)},
		happened(0, pipeline.EventAgentStarted, "bugs", ""),
		happened(10, pipeline.EventAgentActivity, "bugs", "one"),
		happened(20, pipeline.EventAgentActivity, "bugs", "two"),
		happened(30, pipeline.EventAgentActivity, "bugs", "three")))

	all := r.lanes(0, drawn{}, at(40))
	require.Len(t, all, 2)
	assert.Equal(t, "lane-0", all[0].ID)
	assert.Equal(t, "bugs", all[0].Name)
	assert.Equal(t, "claude opus, high", all[0].Runner)
	assert.Equal(t, "0:40", all[0].Time)
	assert.Equal(t, "three", all[0].Now)
	require.Len(t, all[0].Past, 2)
	assert.Equal(t, "two", all[0].Past[0].Text, "newest first")
	assert.Equal(t, agentWaiting, all[1].State)
	assert.Empty(t, all[1].Time)

	r.feed(lines(t, happened(40, pipeline.EventAgentActivity, "bugs", "four"),
		happened(41, pipeline.EventAgentActivity, "late", "a"), happened(42, pipeline.EventAgentActivity, "late", "b")))
	newer := r.lanes(0, drawn{lanes: 2, notes: 2}, at(50))
	require.Len(t, newer, 3)
	require.Len(t, newer[0].Past, 1, "a drawn column gets only what closed since")
	assert.Equal(t, "three", newer[0].Past[0].Text)
	assert.Len(t, newer[2].Past, 1)
	assert.Len(t, r.lanes(0, drawn{lanes: 2, notes: 99}, at(50))[2].Past, 1, "a column the page does not have comes whole")

	r.feed(lines(t, pipeline.Event{Kind: pipeline.EventStage, Stage: "synthesis", At: at(60)},
		happened(60, pipeline.EventAgentStarted, "synthesis", "merging 5 findings")))
	assert.Len(t, r.lanes(0, drawn{}, at(61)), 3)
	merge := r.lanes(1, drawn{}, at(61))
	require.Len(t, merge, 1)
	assert.Equal(t, "Merge", merge[0].Name)
	assert.Equal(t, "Started on merging 5 findings", merge[0].Now)
	assert.Empty(t, (&run{}).lanes(0, drawn{}, at(0)))
}

func TestRun_lanes_states(t *testing.T) {
	begun := happened(0, pipeline.EventAgentStarted, "bugs", "")
	said := happened(5, pipeline.EventAgentActivity, "bugs", "reading")
	found := pipeline.Event{Kind: pipeline.EventFindings, Agent: "bugs", At: at(9),
		Findings: []finding.Finding{{Title: "small", Severity: finding.Minor}, {Title: "bad", Severity: finding.Critical}}}
	tests := []struct {
		name  string
		evs   []pipeline.Event
		over  bool
		state string
		now   string
		aside string
		time  string
	}{
		{name: "not started", state: agentWaiting, now: "Waiting to start"},
		{name: "started", evs: []pipeline.Event{begun}, state: agentRunning, now: "Started", aside: "quiet for 0:30", time: "0:30"},
		{name: "quiet", evs: []pipeline.Event{begun, said}, state: agentRunning, now: "reading", aside: "quiet for 0:25", time: "0:30"},
		{name: "heard from", evs: []pipeline.Event{begun, said, happened(11, pipeline.EventAgentProgress, "bugs", "Bash ls")},
			state: agentRunning, now: "reading", time: "0:30"},
		{name: "retrying", evs: []pipeline.Event{begun, said, happened(9, pipeline.EventAgentRetried, "bugs", "stalled")},
			state: agentRetrying, now: "Retrying: stalled", time: "0:30"},
		{name: "rate limited", evs: []pipeline.Event{begun, happened(9, pipeline.EventRateLimit, "bugs", "wait")},
			state: agentLimited, now: "Rate limited: wait", time: "0:30"},
		{name: "retried and started again", evs: []pipeline.Event{begun, happened(9, pipeline.EventAgentRetried, "bugs", "stalled"),
			happened(12, pipeline.EventAgentState, "bugs", "model: x")}, state: agentRunning, now: "Working again", time: "0:30"},
		{name: "refused and gone", evs: []pipeline.Event{begun, happened(9, pipeline.EventRateLimit, "bugs", "rejected"),
			happened(12, pipeline.EventAgentProgress, "bugs", "exit 1")}, state: agentLimited, now: "Rate limited: rejected", time: "0:30"},
		{name: "failed", evs: []pipeline.Event{begun, said, happened(9, pipeline.EventAgentDegraded, "bugs", "stalled")},
			state: agentDegraded, now: "Failed: stalled", time: "0:09"},
		{name: "done", evs: []pipeline.Event{begun, said, found, happened(9, pipeline.EventAgentDone, "bugs", "2 findings")},
			state: agentDone, now: "Raised 2", time: "0:09"},
		{name: "done with nothing", evs: []pipeline.Event{begun, happened(9, pipeline.EventAgentDone, "bugs", "0 findings")},
			state: agentDone, now: "Raised nothing", time: "0:09"},
		{name: "cut off", evs: []pipeline.Event{begun, said}, over: true, state: agentStopped, now: "reading",
			aside: "stopped when the review ended", time: "0:05"},
		{name: "cut off before it started", over: true, state: agentStopped, now: "Never started", aside: "stopped when the review ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{over: tt.over}
			r.feed(lines(t, append([]pipeline.Event{launch(pipeline.LaunchAgent{Name: "bugs"})}, tt.evs...)...))
			got := r.lanes(0, drawn{}, at(30))
			require.Len(t, got, 1)
			assert.Equal(t, []string{tt.state, tt.now, tt.aside, tt.time}, []string{got[0].State, got[0].Now, got[0].Aside, got[0].Time})
			if tt.name == "done" {
				assert.Equal(t, []finding.Finding{found.Findings[1], found.Findings[0]}, got[0].Raised, "worst first")
			}
		})
	}
}

func TestRun_lanes_timesOfAFinalRound(t *testing.T) {
	r := &run{}
	r.feed(lines(t, happened(0, pipeline.EventAgentStarted, "a", ""), happened(10, pipeline.EventAgentStarted, "b", ""),
		happened(50, pipeline.EventAgentDone, "a", "0 findings")))
	assert.Equal(t, "1:30", r.lanes(0, drawn{}, at(100))[1].Time, "a silent running agent keeps getting longer")
	assert.Equal(t, "1:40", clock(r.elapsed(at(100))))
	r.over = true
	got := r.lanes(0, drawn{}, at(100))
	assert.Equal(t, "0:50", got[0].Time)
	assert.Equal(t, "0:40", got[1].Time, "a final round is measured to its newest event")
	assert.Equal(t, "0:50", clock(r.elapsed(at(100))))
}

func TestRun_lanes_keepWhatTheyWereDrawnFrom(t *testing.T) {
	r := &run{}
	r.feed(lines(t, happened(0, pipeline.EventAgentActivity, "a", "reading"), happened(1, pipeline.EventAgentProgress, "a", "Bash ls")))
	before := r.lanes(0, drawn{}, at(2))
	r.feed(lines(t, happened(3, pipeline.EventAgentProgress, "a", "Bash pwd")))
	assert.Equal(t, []string{"Bash ls"}, before[0].Open.Calls)
}

func TestRun_lanes_verifyGroup(t *testing.T) {
	r := &run{}
	began := launch(pipeline.LaunchAgent{Name: "bugs", Runner: "claude"})
	began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify", Runner: "codex/gpt-6.2-sol:high"}}
	r.feed(lines(t, began, pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: at(0)},
		pipeline.Event{Kind: pipeline.EventStage, Stage: "verify", At: at(9)},
		happened(9, pipeline.EventAgentStarted, "verify app", "app"),
		happened(12, pipeline.EventAgentDone, "verify app", "3 of 4 kept")))
	got := r.lanes(1, drawn{}, at(20))
	require.Len(t, got, 1)
	assert.Equal(t, "verify app", got[0].Name)
	assert.Equal(t, "codex gpt-6.2-sol, high", got[0].Runner)
	assert.Equal(t, "3 of 4 kept", got[0].Now)
}

func TestRun_runner(t *testing.T) {
	tests := []struct{ runner, want string }{
		{"claude", "claude"},
		{"claude/opus:high", "claude opus, high"},
		{"codex:high", "codex, high"},
		{"opencode/ollama/qwen3:8b", "opencode ollama/qwen3:8b"},
		{"opencode/ollama/qwen3:8b:high", "opencode ollama/qwen3:8b, high"},
		{"opencode/openrouter/qwen/qwen3-coder:free", "opencode openrouter/qwen/qwen3-coder:free"},
	}
	for _, tt := range tests {
		t.Run(tt.runner, func(t *testing.T) {
			r := &run{}
			r.feed(lines(t, launch(pipeline.LaunchAgent{Name: "bugs", Runner: tt.runner})))
			assert.Equal(t, tt.want, r.lanes(0, drawn{}, start)[0].Runner)
		})
	}
}

func TestRun_steps(t *testing.T) {
	stage := func(sec int, name string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventStage, Stage: name, At: at(sec)}
	}
	found := func(sec, n int, agent string) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventFindings, Agent: agent, At: at(sec), Findings: make([]finding.Finding, n)}
	}
	began := launch(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "docs"})
	began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify"}}
	r := &run{}
	r.feed(lines(t, began))
	assert.Equal(t, []step{{Name: "find", Title: "Find", State: stepWaiting}, {Name: "synthesis", Title: "Merge", State: stepWaiting},
		{Name: "verify", Title: "Verify", State: stepWaiting}}, r.steps(at(0)))

	r.feed(lines(t, stage(0, "find"), found(5, 3, "bugs"), happened(5, pipeline.EventAgentDone, "bugs", "3 findings")))
	assert.Equal(t, step{Name: "find", Title: "Find", State: stepRunning, Time: "0:10", Figure: "1 of 2 done"}, r.steps(at(10))[0])

	r.feed(lines(t, happened(12, pipeline.EventAgentDegraded, "docs", "stalled"), stage(12, "synthesis"),
		found(20, 2, "synthesis"), happened(20, pipeline.EventAgentDone, "synthesis", "2 findings"), stage(20, "verify")))
	got := r.steps(at(30))
	assert.Equal(t, step{Name: "find", Title: "Find", State: stepDone, Time: "0:12", Figure: "3 raised", Failed: 1}, got[0])
	assert.Equal(t, step{Name: "synthesis", Title: "Merge", State: stepDone, Time: "0:08", Figure: "2 left"}, got[1])
	assert.Equal(t, step{Name: "verify", Title: "Verify", State: stepRunning, Time: "0:10"}, got[2])

	r.over = true
	assert.Equal(t, stepDone, r.steps(at(30))[2].State)
	r.broken = true
	assert.Equal(t, []string{stepDone, stepDone, stepStopped},
		[]string{r.steps(at(30))[0].State, r.steps(at(30))[1].State, r.steps(at(30))[2].State}, "a run without a report ended in its last stage")

	t.Run("a skipped stage is not announced", func(t *testing.T) {
		began := launch()
		began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis", Skipped: true}, {Name: "verify"}}
		r := &run{}
		r.feed(lines(t, began))
		got := r.steps(at(0))
		require.Len(t, got, 2)
		assert.Equal(t, "verify", got[1].Name)
	})

	t.Run("no launch record", func(t *testing.T) {
		r := &run{}
		r.feed(lines(t, stage(0, "find"), stage(5, "tidy")))
		got := r.steps(at(9))
		require.Len(t, got, 2)
		assert.Equal(t, "tidy", got[1].Title)
	})
}
