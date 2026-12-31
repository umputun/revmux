package web

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/archive"
	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
)

func at(sec int) time.Time { return start.Add(time.Duration(sec) * time.Second) }

func happened(sec int, kind pipeline.EventKind, agent, text string, found ...finding.Finding) pipeline.Event {
	return pipeline.Event{Kind: kind, Agent: agent, Text: text, At: at(sec), Findings: found}
}

func entered(sec int, name string) pipeline.Event {
	return pipeline.Event{Kind: pipeline.EventStage, Stage: name, At: at(sec)}
}

func judged(id string, v finding.Verdict) finding.Finding {
	return finding.Finding{ID: id, Title: id, Severity: finding.Major, Verdict: v}
}

func TestRun_strayVerdictDecidesNothing(t *testing.T) {
	r := &run{}
	r.feed(lines(t, launch(pipeline.LaunchAgent{Name: "bugs"}), entered(0, "find"),
		happened(1, pipeline.EventFindings, "bugs", "", judged("a", finding.Confirmed)), entered(2, "verify")))
	assert.Empty(t, r.found[0].Verdict)
	r.feed(lines(t, happened(3, pipeline.EventAgentStarted, "verify a", "a", judged("a", finding.Confirmed))))
	assert.Contains(t, r.progress(), "0 of 1 finding checked.")
	r.feed(lines(t, happened(4, pipeline.EventAgentDone, "verify a", "", judged("a", finding.Rejected))))
	assert.Contains(t, r.progress(), "1 of 1 finding checked.")
}

func TestRun_row(t *testing.T) {
	begun := happened(0, pipeline.EventAgentStarted, "bugs", "")
	said := happened(5, pipeline.EventAgentActivity, "bugs", "reading")
	command := happened(11, pipeline.EventAgentProgress, "bugs", "Bash ls")
	tests := []struct {
		name string
		evs  []pipeline.Event
		over bool
		want row
	}{
		{name: "not started", want: row{State: agentWaiting, Said: "Waiting to start"}},
		{name: "started", evs: []pipeline.Event{begun}, want: row{State: agentRunning, Said: "Started", Quiet: "Quiet for 0:30", Time: "0:30"}},
		{name: "quiet", evs: []pipeline.Event{begun, said}, want: row{State: agentRunning, Said: "reading", Quiet: "Quiet for 0:25", Time: "0:30"}},
		{name: "runs a command", evs: []pipeline.Event{begun, said, command},
			want: row{State: agentRunning, Said: "reading", Command: "ls", Time: "0:30"}},
		{name: "speaks after a command", evs: []pipeline.Event{begun, command, happened(12, pipeline.EventAgentActivity, "bugs", "found it")},
			want: row{State: agentRunning, Said: "found it", Time: "0:30"}},
		{name: "retrying", evs: []pipeline.Event{begun, said, command, happened(12, pipeline.EventAgentRetried, "bugs", "stalled")},
			want: row{State: agentRetrying, Said: "Retrying: stalled", Time: "0:30"}},
		{name: "retried and started again", evs: []pipeline.Event{begun, happened(9, pipeline.EventAgentRetried, "bugs", "stalled"),
			happened(12, pipeline.EventAgentState, "bugs", "model: x")}, want: row{State: agentRunning, Said: "Working again", Time: "0:30"}},
		{name: "retried and runs a command", evs: []pipeline.Event{begun, happened(9, pipeline.EventAgentRetried, "bugs", "stalled"), command},
			want: row{State: agentRunning, Said: "Working again", Command: "ls", Time: "0:30"}},
		{name: "rate limited", evs: []pipeline.Event{begun, happened(11, pipeline.EventRateLimit, "bugs", "wait")},
			want: row{State: agentLimited, Said: "Rate limited: wait", Time: "0:30"}},
		{name: "refused and gone", evs: []pipeline.Event{begun, happened(9, pipeline.EventRateLimit, "bugs", "rejected"),
			happened(12, pipeline.EventAgentProgress, "bugs", "exit 1")}, want: row{State: agentLimited, Said: "Rate limited: rejected", Time: "0:30"}},
		{name: "a provider's wait", evs: []pipeline.Event{begun, happened(12, pipeline.EventAgentState, "bugs", "retrying (attempt 2) in 30s")},
			want: row{State: agentRunning, Said: "retrying (attempt 2) in 30s", Time: "0:30"}},
		{name: "failed", evs: []pipeline.Event{begun, said, happened(9, pipeline.EventAgentDegraded, "bugs", "stalled")},
			want: row{State: agentDegraded, Finished: true, Said: "Failed: stalled", Time: "0:09"}},
		{name: "done", evs: []pipeline.Event{begun, happened(9, pipeline.EventFindings, "bugs", "", judged("a", ""), judged("b", "")),
			happened(9, pipeline.EventAgentDone, "bugs", "2 findings")}, want: row{State: agentDone, Finished: true, Said: "Found 2", Time: "0:09"}},
		{name: "done with nothing", evs: []pipeline.Event{begun, happened(9, pipeline.EventAgentDone, "bugs", "0 findings")},
			want: row{State: agentDone, Finished: true, Said: "Found nothing", Time: "0:09"}},
		{name: "cut off", evs: []pipeline.Event{begun, said}, over: true,
			want: row{State: agentStopped, Finished: true, Said: "Stopped when the review ended", Time: "0:05"}},
		{name: "cut off before it started", over: true, want: row{State: agentStopped, Finished: true, Said: "Stopped when the review ended"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{over: tt.over}
			r.feed(lines(t, append([]pipeline.Event{launch(pipeline.LaunchAgent{Name: "bugs"})}, tt.evs...)...))
			tt.want.ID, tt.want.Name, tt.want.Class = "row-0", "bugs", r.agents[0].class
			assert.Equal(t, []row{tt.want}, r.rows(0, at(30)))
		})
	}
}

func TestRun_row_laterStages(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		evs   []pipeline.Event
		label string
		said  string
	}{
		{name: "the merge", agent: "synthesis", evs: []pipeline.Event{happened(1, pipeline.EventFindings, "synthesis", "", judged("a", "")),
			happened(2, pipeline.EventAgentDone, "synthesis", "1 findings")}, label: "synthesis", said: "Merged into 1"},
		{name: "a check", agent: "verify app", evs: []pipeline.Event{
			happened(1, pipeline.EventAgentStarted, "verify app", "app/store", judged("a", ""), judged("b", ""), judged("c", "")),
			happened(2, pipeline.EventAgentDone, "verify app", "2 of 3 kept",
				judged("a", finding.Confirmed), judged("b", finding.Refined), judged("c", finding.Rejected))},
			label: "app/store", said: "Checked, 2 of 3 confirmed"},
		{name: "a check that gave no verdicts, on root files", agent: "verify root", evs: []pipeline.Event{
			happened(1, pipeline.EventAgentStarted, "verify root", ".", judged("a", ""), judged("b", "")),
			happened(2, pipeline.EventAgentDone, "verify root", "2 of 2 kept", judged("a", finding.Unverified), judged("b", finding.Unverified))},
			label: "verify root", said: "Checked, 0 of 2 confirmed, 2 could not be checked"},
		{name: "a check of one reviewer's findings", agent: "verify bugs", evs: []pipeline.Event{
			happened(1, pipeline.EventAgentStarted, "verify bugs", "bugs", judged("a", "")),
			happened(2, pipeline.EventAgentDone, "verify bugs", "1 of 1 kept", judged("a", finding.Confirmed))},
			label: "verify bugs", said: "Checked, 1 of 1 confirmed"},
		{name: "a check of two directories", agent: "verify docs", evs: []pipeline.Event{
			happened(1, pipeline.EventAgentStarted, "verify docs", "docs, site", judged("a", "")),
			happened(2, pipeline.EventAgentDone, "verify docs", "1 of 1 kept", judged("a", finding.Confirmed))},
			label: "docs, site", said: "Checked, 1 of 1 confirmed"},
		{name: "a check that did not name its findings", agent: "verify app", evs: []pipeline.Event{
			happened(1, pipeline.EventAgentStarted, "verify app", "app/store"), happened(2, pipeline.EventAgentDone, "verify app", "2 of 3 kept")},
			label: "app/store", said: "Checked, 2 of 3 kept"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &run{}
			r.feed(lines(t, append([]pipeline.Event{entered(0, "find"), entered(1, "later")}, tt.evs...)...))
			got := r.rows(1, at(9))
			require.Len(t, got, 1)
			assert.Equal(t, []string{tt.label, tt.said}, []string{got[0].Name, got[0].Said})
			assert.Equal(t, []string{tt.label, tt.said}, []string{r.log(0)[0].Agent, r.log(0)[0].Text}, "the log says the same")
		})
	}
}

func TestRun_elapsed(t *testing.T) {
	r := &run{}
	assert.Zero(t, r.elapsed(at(100)))
	r.feed(lines(t, happened(0, pipeline.EventAgentStarted, "a", ""), happened(50, pipeline.EventAgentDone, "a", "0 findings")))
	assert.Equal(t, 100*time.Second, r.elapsed(at(100)))
	r.over = true
	assert.Equal(t, 50*time.Second, r.elapsed(at(100)), "a final round is measured to its newest event")
}

func TestRun_progress(t *testing.T) {
	began := launch(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "docs"})
	began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify"}}
	r := &run{}
	r.feed(lines(t, began))
	assert.Equal(t, "The review is starting.", r.progress())
	for _, tt := range []struct {
		evs  []pipeline.Event
		want string
	}{
		{[]pipeline.Event{entered(0, "find")}, "Step 1 of 3, looking for problems."},
		{[]pipeline.Event{happened(1, pipeline.EventFindings, "bugs", "", judged("a", ""), judged("b", ""), judged("c", "")),
			happened(1, pipeline.EventAgentDone, "bugs", "")}, "Step 1 of 3, looking for problems. 1 of 2 reviewers finished."},
		{[]pipeline.Event{happened(2, pipeline.EventAgentDegraded, "docs", "stalled")},
			"Step 1 of 3, looking for problems. 1 of 2 reviewers finished, 1 failed."},
		{[]pipeline.Event{entered(3, "synthesis")}, "Step 2 of 3, merging what the reviewers found."},
		{[]pipeline.Event{entered(4, "verify")}, "Step 3 of 3, checking each finding against the code."},
		{[]pipeline.Event{happened(5, pipeline.EventAgentStarted, "verify a", "a", judged("a", ""), judged("b", ""))},
			"Step 3 of 3, checking each finding against the code. 0 of 3 findings checked."},
		{[]pipeline.Event{happened(6, pipeline.EventAgentDone, "verify a", "", judged("a", finding.Confirmed), judged("b", finding.Unverified))},
			"Step 3 of 3, checking each finding against the code. 1 of 3 findings checked, 1 could not be checked."},
	} {
		r.feed(lines(t, tt.evs...))
		assert.Equal(t, tt.want, r.progress())
	}

	t.Run("skipped stages are no steps", func(t *testing.T) {
		began := launch()
		began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis", Skipped: true}, {Name: "verify"}}
		r := &run{}
		r.feed(lines(t, began, entered(0, "find")))
		assert.Equal(t, "Step 1 of 2, looking for problems.", r.progress())
	})
	t.Run("no launch record", func(t *testing.T) {
		r := &run{}
		r.feed(lines(t, entered(0, "tidy")))
		assert.Equal(t, "Step 1, tidy.", r.progress())
	})
}

func TestServer_list(t *testing.T) {
	type shown struct {
		check string
		items map[string]string
	}
	groups := func(t *testing.T, s *Server) []shown {
		t.Helper()
		ls, err := s.list(at(30))
		require.NoError(t, err)
		out := make([]shown, 0, len(ls.Groups))
		for _, g := range ls.Groups {
			sh := shown{items: map[string]string{}}
			if g.Check != nil {
				sh.check = g.Check.Name
			}
			for _, it := range g.Items {
				sh.items[it.Finding.ID] = it.Result
			}
			out = append(out, sh)
		}
		return out
	}
	began := launch(pipeline.LaunchAgent{Name: "bugs"})
	began.Launch.Stages = []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify"}}
	merged := []pipeline.Event{began, entered(0, "find"), happened(1, pipeline.EventFindings, "bugs", "", judged("a", ""), judged("x", "")),
		entered(2, "synthesis"), happened(3, pipeline.EventFindings, "synthesis", "", judged("a", ""), judged("b", ""), judged("c", "")), entered(4, "verify")}
	first := happened(5, pipeline.EventAgentStarted, "verify one", "app/one", judged("a", ""))

	tests := []struct {
		name  string
		evs   []pipeline.Event
		state archive.RoundState
		want  []shown
	}{
		{name: "raised", evs: merged[:3], state: archive.RoundActive, want: []shown{{items: map[string]string{"a": "", "x": ""}}}},
		{name: "merging replaces what was raised", evs: merged, state: archive.RoundActive,
			want: []shown{{items: map[string]string{"a": "", "b": "", "c": ""}}}},
		{name: "a check takes its finding, the others wait", evs: append(merged[:6:6], first), state: archive.RoundActive,
			want: []shown{{"app/one", map[string]string{"a": "Being checked"}},
				{items: map[string]string{"b": "Waiting for its check", "c": "Waiting for its check"}}}},
		{name: "verdicts, and a group canceled before it started", evs: append(merged[:6:6], first,
			happened(6, pipeline.EventAgentDone, "verify one", "", judged("a", finding.Rejected)),
			happened(7, pipeline.EventAgentDegraded, "verify two", "canceled", judged("b", finding.Unverified), judged("c", finding.Unverified))),
			state: archive.RoundActive, want: []shown{{"app/one", map[string]string{"a": "Not a problem"}},
				{"verify two", map[string]string{"b": "Not checked", "c": "Not checked"}}}},
		{name: "nothing waits once the review has ended", evs: append(merged[:6:6], first), state: archive.RoundIncomplete,
			want: []shown{{"app/one", map[string]string{"a": ""}}, {items: map[string]string{"b": "", "c": ""}}}},
		{name: "checks that do not name their findings", evs: append(merged[:6:6], happened(5, pipeline.EventAgentStarted, "verify one", "app/one")),
			state: archive.RoundActive, want: []shown{{check: "app/one", items: map[string]string{}}, {items: map[string]string{"a": "", "b": "", "c": ""}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rd := &roundScript{state: tt.state}
			rd.add(t, tt.evs...)
			s, _ := serverOver(t, rd)
			s.refresh()
			assert.Equal(t, tt.want, groups(t, s))
		})
	}
}

func TestServer_list_rows(t *testing.T) {
	names := func(rows []row) []string {
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return out
	}
	rd := &roundScript{state: archive.RoundActive}
	rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "docs"}))
	s, _ := serverOver(t, rd)
	for _, tt := range []struct {
		evs       []pipeline.Event
		past      string
		now, gone []string
	}{
		{evs: []pipeline.Event{entered(0, "find"), happened(1, pipeline.EventFindings, "bugs", "", judged("a", ""))},
			now: []string{"bugs", "docs"}, gone: []string{}},
		{evs: []pipeline.Event{entered(60, "synthesis"), happened(61, pipeline.EventAgentStarted, "synthesis", "")},
			past: "2 reviewers found 1 in 1:00", now: []string{"synthesis"}, gone: []string{"bugs", "docs"}},
		{evs: []pipeline.Event{happened(62, pipeline.EventFindings, "synthesis", "", judged("a", "")), entered(63, "verify"),
			happened(64, pipeline.EventAgentStarted, "verify one", "app/one", judged("a", ""))},
			past: "2 reviewers found 1 in 1:00, merged into 1", now: []string{}, gone: []string{"bugs", "docs", "synthesis"}},
	} {
		rd.add(t, tt.evs...)
		s.refresh()
		ls, err := s.list(at(70))
		require.NoError(t, err)
		assert.Equal(t, tt.past, ls.Past)
		assert.Equal(t, tt.now, names(ls.Rows))
		assert.Equal(t, tt.gone, names(ls.PastRows))
	}
}

func TestServer_title(t *testing.T) {
	both := []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify"}}
	found := func(agent string, n int) pipeline.Event {
		return pipeline.Event{Kind: pipeline.EventFindings, Agent: agent, At: start, Findings: make([]finding.Finding, n)}
	}
	merge := entered(1, "synthesis")
	tests := []struct {
		name   string
		stages []pipeline.LaunchPrompt
		evs    []pipeline.Event
		state  archive.RoundState
		title  string
		note   string
	}{
		{name: "nothing yet", stages: both, state: archive.RoundActive, title: "No findings yet", note: "a reviewer hands them in when it is done"},
		{name: "both stages ahead", stages: both, evs: []pipeline.Event{found("bugs", 2)}, state: archive.RoundActive,
			title: "2 raised so far", note: "not checked or merged yet, so there can be doubles"},
		{name: "no verify", stages: []pipeline.LaunchPrompt{{Name: "synthesis"}, {Name: "verify", Skipped: true}},
			evs: []pipeline.Event{found("bugs", 2)}, state: archive.RoundActive, title: "2 raised so far", note: "not merged yet, so there can be doubles"},
		{name: "no synthesis", stages: []pipeline.LaunchPrompt{{Name: "synthesis", Skipped: true}, {Name: "verify"}},
			evs: []pipeline.Event{found("bugs", 2)}, state: archive.RoundActive, title: "2 raised so far", note: "not checked yet"},
		{name: "neither", evs: []pipeline.Event{found("bugs", 2)}, state: archive.RoundActive, title: "2 raised so far"},
		{name: "being merged", stages: both, evs: []pipeline.Event{found("bugs", 2), merge}, state: archive.RoundActive,
			title: "2 raised so far", note: "not checked or merged yet, so there can be doubles"},
		{name: "merged", stages: both, evs: []pipeline.Event{found("bugs", 2), merge, found("synthesis", 1)}, state: archive.RoundActive, title: "1 finding"},
		{name: "merged to nothing", stages: both, evs: []pipeline.Event{found("bugs", 2), merge, found("synthesis", 0)}, state: archive.RoundActive,
			title: "No findings", note: "nothing is left after merging"},
		{name: "being checked", stages: both, evs: []pipeline.Event{found("bugs", 2), entered(2, "verify"),
			happened(3, pipeline.EventAgentStarted, "verify a", "a", judged("a", ""))}, state: archive.RoundActive, title: "2 findings", note: "2 not checked yet"},
		{name: "ended", stages: both, evs: []pipeline.Event{found("bugs", 2)}, state: archive.RoundIncomplete,
			title: "2 findings", note: "the review ended before they made it into a report"},
		{name: "ended with nothing", stages: both, state: archive.RoundIncomplete, title: "No findings"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			began := launch(pipeline.LaunchAgent{Name: "bugs"})
			began.Launch.Stages = tt.stages
			rd := &roundScript{state: tt.state}
			rd.add(t, append([]pipeline.Event{began, entered(0, "find")}, tt.evs...)...)
			s, _ := serverOver(t, rd)
			s.refresh()
			ls, err := s.list(at(9))
			require.NoError(t, err)
			assert.Equal(t, []string{tt.title, tt.note}, []string{ls.Title, ls.Note})
		})
	}
}

func TestServer_reported(t *testing.T) {
	rd := &roundScript{state: archive.RoundReported, report: finding.Report{
		Findings: []finding.Finding{{ID: "small", Severity: finding.Minor, Verdict: finding.Unverified}, {ID: "odd", Severity: "cosmic"},
			{ID: "bad", Severity: finding.Critical, Verdict: finding.Refined, Sources: []string{"bugs", "gone"}}},
		Rejected:      []finding.Finding{{ID: "not-so", Verdict: finding.Rejected, Reason: "guarded above"}},
		Immaterial:    []finding.Finding{{ID: "tiny", Verdict: finding.Immaterial}},
		PreExisting:   []finding.Finding{{ID: "old", Verdict: finding.Confirmed}},
		OpenQuestions: []finding.Finding{{ID: "ask"}},
	}}
	rd.add(t, launch(pipeline.LaunchAgent{Name: "bugs", Color: "6"}), entered(0, "find"),
		happened(9, pipeline.EventFindings, "bugs", "", make([]finding.Finding, 7)...), entered(10, "synthesis"),
		happened(12, pipeline.EventFindings, "synthesis", "", make([]finding.Finding, 5)...))
	s, _ := serverOver(t, rd)
	s.refresh()
	ls, err := s.reported(at(99))
	require.NoError(t, err)

	assert.Equal(t, "1 reviewer found 7 in 0:10, merged into 5, 3 in the report", ls.Past)
	assert.Len(t, ls.PastRows, 2)
	assert.Empty(t, ls.Rows)
	require.Len(t, ls.Groups, 1)
	got := map[string]string{}
	order := make([]string, 0, 7)
	for _, it := range append(ls.Groups[0].Items, ls.Aside...) {
		got[it.Finding.ID] = it.Result
		order = append(order, it.Finding.ID)
	}
	assert.Equal(t, []string{"bad", "small", "odd", "ask", "not-so", "tiny", "old"}, order)
	assert.Equal(t, map[string]string{"bad": "Confirmed, corrected", "small": "Not checked", "odd": "", "ask": "A question for the author", "not-so": "Not a problem",
		"tiny": "True, but does not matter", "old": "Was there before the change"}, got)
	assert.Equal(t, []source{{Name: "bugs", Class: "c-6"}, {Name: "gone"}}, ls.Groups[0].Items[0].Sources)
	assert.Equal(t, "guarded above", ls.Aside[1].Preview)
	assert.False(t, ls.Aside[3].Holds, "a verdict a merge let through is no result of a check")
	assert.Equal(t, "3 findings, 1 critical, 1 minor, 1 cosmic. 4 more set aside.", s.headline())
}

func TestFingerprint_list(t *testing.T) {
	base := func() *list {
		return &list{Title: "1 finding", Rows: []row{{ID: "row-0", State: agentRunning}}, Groups: []group{{Items: []item{{ID: "f-a"}}}}}
	}
	same := base()
	same.Rows[0].State, same.Rows[0].Said, same.Rows[0].Command, same.Rows[0].Time, same.Rows[0].Quiet = agentRetrying, "x", "ls", "0:01", "Quiet"
	assert.Equal(t, fingerprint(base()), fingerprint(same), "live words travel on their own")

	for name, change := range map[string]func(l *list){
		"a finished agent": func(l *list) { l.Rows[0].Finished = true },
		"a verdict":        func(l *list) { l.Groups[0].Items[0].Result = "Confirmed" },
		"another grouping": func(l *list) { l.Groups[0].Check = &row{ID: "row-1"} },
		"a color":          func(l *list) { l.Styles = ".c-ff8800{color:#ff8800}" },
		"what is past":     func(l *list) { l.Past = "4 reviewers" },
	} {
		t.Run(name, func(t *testing.T) {
			l := base()
			change(l)
			assert.NotEqual(t, fingerprint(base()), fingerprint(l))
		})
	}
}
