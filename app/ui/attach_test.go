package ui

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/finding"
	"github.com/umputun/revmux/app/pipeline"
	"github.com/umputun/revmux/app/prompt"
)

func attached(t *testing.T, msgs ...tea.Msg) Model {
	t.Helper()
	m := New(ModelConfig{Attached: true, Task: "pr-1", Run: "round-1"})
	return feed(t, m, append([]tea.Msg{tea.WindowSizeMsg{Width: 120, Height: 40}}, msgs...)...)
}

func launched(agents ...pipeline.LaunchAgent) pipeline.Event {
	return pipeline.Event{Kind: pipeline.EventResolved, At: at, Launch: &pipeline.Launch{
		Task: "pr-1", Run: "round-1", Profile: pipeline.LaunchPrompt{Name: "comprehensive"}, Agents: agents}}
}

func emitted(agent string, n int) pipeline.Event {
	return pipeline.Event{Kind: pipeline.EventFindings, Agent: agent, At: at, Findings: make([]finding.Finding, n)}
}

func TestModel_adopt(t *testing.T) {
	ev := launched(pipeline.LaunchAgent{Name: "bugs", Color: "#ff8800"}, pipeline.LaunchAgent{Name: "impl"},
		pipeline.LaunchAgent{Name: "tests", Color: "\x1b[2J"})

	t.Run("the launch record brings the rows, the colors and the profile", func(t *testing.T) {
		m := attached(t, EventsMsg{ev})
		require.Len(t, m.agents, 3)
		assert.Equal(t, stateWaiting, m.agents[0].state)
		assert.Equal(t, "#ff8800", m.agents[0].spec.Color)
		assert.Equal(t, prompt.DerivedSpec("impl").Color, m.agents[1].spec.Color)
		assert.Equal(t, prompt.DerivedSpec("tests").Color, m.agents[2].spec.Color)
		assert.Contains(t, m.header(), "comprehensive")
	})

	t.Run("a live run keeps the roster it was given", func(t *testing.T) {
		m := feed(t, New(ModelConfig{Roster: roster(), Profile: "focused"}), ev)
		assert.Len(t, m.agents, 2)
		assert.Equal(t, "focused", m.cfg.Profile)
	})
}

func TestModel_attachedFindingsCount(t *testing.T) {
	find := pipeline.Event{Kind: pipeline.EventStage, Stage: "find", At: at}
	synthesis := pipeline.Event{Kind: pipeline.EventStage, Stage: "synthesis", At: at}
	tests := []struct {
		name string
		open EventsMsg
	}{
		{name: "launch record", open: EventsMsg{launched(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "impl"}), find}},
		{name: "no launch record", open: EventsMsg{find}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := attached(t, tt.open, EventsMsg{emitted("bugs", 3), emitted("impl", 2)})
			assert.Equal(t, 5, m.found.total)
			m = feed(t, m, EventsMsg{synthesis, emitted("synthesis", 4)})
			assert.Equal(t, 4, m.found.total)
		})
	}
}

func TestModel_attachedQuit(t *testing.T) {
	m := attached(t)
	assert.Contains(t, m.header(), "q to detach")
	_, cmd := m.Update(press("q"))
	require.NotNil(t, cmd)
	assert.Equal(t, tea.Quit(), cmd())

	m = feed(t, m, CompletedMsg{Report: report()}, press("/"))
	assert.NotContains(t, m.header(), "q to detach")
	_, cmd = m.Update(press("q"))
	assert.Nil(t, cmd, "q is text while a filter is typed")
}

func TestModel_end(t *testing.T) {
	m := attached(t, EventsMsg{
		launched(pipeline.LaunchAgent{Name: "bugs"}, pipeline.LaunchAgent{Name: "impl"}, pipeline.LaunchAgent{Name: "tests"}),
		event(pipeline.EventAgentDone, "bugs", ""), event(pipeline.EventAgentActivity, "impl", "reading the diff"),
	}, EndedMsg("ended without a report"))

	assert.Equal(t, stateDone, m.agents[0].state)
	assert.Equal(t, stateStopped, m.agents[1].state)
	assert.Equal(t, stateStopped, m.agents[2].state)
	assert.Contains(t, m.header(), "ended without a report")
	assert.NotContains(t, m.header(), "detach")
	assert.NotContains(t, m.header(), "complete ")
	assert.Contains(t, m.View(), "reading the diff", "the log stays readable")
}

func TestModel_notice(t *testing.T) {
	m := attached(t, NoticeMsg("unreadable event: unexpected end of JSON input"))
	assert.Contains(t, m.View(), "unreadable event: unexpected end of JSON input")

	long := "decode /Users/someone/dev/project/.revmux/tasks/pr-123/01-initial/findings.json: unexpected end of JSON input"
	m = feed(t, attached(t), tea.WindowSizeMsg{Width: 60, Height: 30}, NoticeMsg(long))
	var joined strings.Builder
	for line := range strings.SplitSeq(ansi.Strip(m.View()), "\n") {
		joined.WriteString(strings.TrimSpace(line) + " ")
	}
	assert.Contains(t, joined.String(), "end of JSON input", "the cause after a long path is wrapped, never clipped")
}

func TestModel_attachedInputs(t *testing.T) {
	doc := func(name, content string) InputDocument {
		return InputDocument{Name: name, Label: name, Path: "input/" + name, Content: content, Markdown: true}
	}
	scope, profile, note := doc("scope", "the scope text"), doc("profile", "the profile text"), doc("note.md", "the note text")

	t.Run("a document the reader has open stays open when one appears before it", func(t *testing.T) {
		m := attached(t, InputsMsg{scope, note}, press("i"), press("2"))
		require.Contains(t, ansi.Strip(m.View()), "the note text")
		m = feed(t, m, InputsMsg{scope, profile, note})
		assert.Equal(t, 2, m.view.tab)
		assert.Contains(t, ansi.Strip(m.View()), "the note text")
		assert.Contains(t, ansi.Strip(feed(t, m, press("2")).View()), "the profile text")
	})

	t.Run("a document left open is found again on return", func(t *testing.T) {
		m := attached(t, InputsMsg{scope, note}, press("i"), press("2"), press("i"), InputsMsg{scope, profile, note})
		assert.Equal(t, 0, m.view.tab, "the review tab is untouched")
		assert.Contains(t, ansi.Strip(feed(t, m, press("i")).View()), "the note text")
	})

	t.Run("a document that is gone falls back to the first", func(t *testing.T) {
		m := attached(t, InputsMsg{scope, note}, press("i"), press("2"), InputsMsg{scope})
		assert.Equal(t, 0, m.view.tab)
		assert.Contains(t, ansi.Strip(m.View()), "the scope text")
	})

	t.Run("no documents left closes the viewer", func(t *testing.T) {
		m := attached(t, InputsMsg{scope}, press("i"), InputsMsg{})
		assert.Equal(t, modeReview, m.view.mode)
	})
	long := doc("scope", strings.Repeat("line\n\n", 60)+"end")
	four := launched(pipeline.LaunchAgent{Name: "a"}, pipeline.LaunchAgent{Name: "b"}, pipeline.LaunchAgent{Name: "c"}, pipeline.LaunchAgent{Name: "d"})
	first := func(m Model) string { return ansi.Strip(m.detailPane()[0]) }

	t.Run("agents appearing do not scroll the open document", func(t *testing.T) {
		m := attached(t, InputsMsg{long}, press("i"))
		require.Equal(t, "input/scope", first(m))
		m = feed(t, m, InputsMsg{long, profile}, EventsMsg{four})
		assert.Equal(t, "input/scope", first(m))
	})

	t.Run("nor one left for later", func(t *testing.T) {
		m := attached(t, InputsMsg{long}, press("i"), press("i"), InputsMsg{long, profile}, EventsMsg{four}, press("i"))
		assert.Equal(t, "input/scope", first(m))
	})

	t.Run("a document filled while open shows its start", func(t *testing.T) {
		m := attached(t, InputsMsg{doc("scope", "")}, press("i"), InputsMsg{long})
		assert.Equal(t, "input/scope", first(m))
	})
}

func TestModel_attachedControlCharacters(t *testing.T) {
	m := attached(t, EventsMsg{launched(pipeline.LaunchAgent{Name: "b\x1b[2J\nugs", Runner: "claude"}),
		event(pipeline.EventAgentActivity, "b\x1b[2J\nugs", "read\x1b[2Jing")}, NoticeMsg("bad\x1b[2J\nline"))
	view := m.View()
	assert.NotContains(t, view, "\x1b[2J")
	for _, want := range []string{"b\uFFFD[2J\uFFFDugs", "read\uFFFD[2Jing", "bad\uFFFD[2J\uFFFDline"} {
		assert.Contains(t, ansi.Strip(view), want)
	}
	assert.Len(t, m.agents, 1, "the event finds the row the launch record opened")
}

func TestModel_controlReferences(t *testing.T) {
	refs := []string{"&#27;[8mhidden", "&#x1B;]8;;http://evil&#7;text", "&#0000027[2J", "&amp;#27;[2J", "&amp;amp;#27;[2J", "&#155;2J", "&#13;x"}
	shapes := []string{"%s", "# %s", "- %s", "> %s", "**%s**", "[%s](http://x/y)", "[a](http://x/%s)", "| a |\n|-|\n| %s |", "`%s`", "```\n%s\n```", "%s <b>"}
	ours := regexp.MustCompile("\x1b\\[[0-9;]*m|\x1b\\]8;id=\\d+;http://x/[^\x1b\a]*\a|\x1b\\]8;;\a")

	for _, profile := range []termenv.Profile{termenv.TrueColor, termenv.ANSI256} {
		for _, ref := range refs {
			for _, shape := range shapes {
				src := strings.ReplaceAll(shape, "%s", ref)
				m := feed(t, New(ModelConfig{}), tea.WindowSizeMsg{Width: 120, Height: 40})
				m.md.profile = profile
				m = feed(t, m, CompletedMsg{Report: finding.Report{Findings: []finding.Finding{{Severity: finding.Major, Title: "x", Body: src}}}})
				view := m.View()
				assert.NotContains(t, view, "\x1b[8m", src)
				rest := ours.ReplaceAllString(view, "")
				assert.False(t, strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }), "%q: %q", src, rest)
			}
		}
	}

	for _, src := range []string{"~~x &`#27;`[8mhidden~~", "~~&*#27;*[2J~~", "~~&#*27;*[2J~~", "~~&\n#27;[8mhidden~~",
		"| a |\n|-|\n| <http://a%C2%9B2J.com/> |", "| a |\n|-|\n| ![](http://a%C2%9B2J.com/x.png) |", "| a |\n|-|\n| <http://a%9B2J.com/> |"} {
		m := attached(t)
		out := strings.Join(m.md.render(src, 80), "\n")
		assert.True(t, utf8.ValidString(out), src)
		assert.False(t, strings.ContainsFunc(ansi.Strip(out), func(r rune) bool { return unicode.IsControl(r) && r != '\n' }), "%q: %q", src, out)
		assert.NotContains(t, out, "\x1b[8m", src)
		assert.Regexp(t, `hidden|2J`, ansi.Strip(out), "the text around it stays")
	}
	assert.NotContains(t, strings.Join(attached(t).md.render("~~gone &amp; done~~", 80), "\n"), "~~", "an ordinary strikethrough is rendered")

	m := attached(t, InputsMsg{{Name: "scope", Label: "scope", Content: "&#27;[2J &#65;&amp;B [link](http://x/y)", Markdown: true}}, press("i"))
	assert.Contains(t, ansi.Strip(m.View()), "\uFFFD[2J A&B link")
	assert.Contains(t, m.View(), ";http://x/y\a", "links stay")
}
