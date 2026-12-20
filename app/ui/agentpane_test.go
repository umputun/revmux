package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/revmux/app/pipeline"
)

func TestModel_agentLines(t *testing.T) {
	m := feed(t, New(ModelConfig{Roster: roster()}),
		event(pipeline.EventAgentStarted, "bugs+impl", "bugs, impl"),
		event(pipeline.EventAgentActivity, "bugs+impl", "Reading the executor first."),
		event(pipeline.EventAgentActivity, "codex", "Checking the teardown path."),
	)

	t.Run("the focused agent's own scrollback", func(t *testing.T) {
		assert.Equal(t, []string{"16:02:11 started [bugs, impl]", "16:02:11 Reading the executor first."},
			m.agentLinesAt(1),
			"timestamp then text, wrapped and markdown-rendered like the combined log")
		assert.Equal(t, []string{"16:02:11 Checking the teardown path."}, m.agentLinesAt(2),
			"one pane never shows another agent's lines")
	})

	t.Run("an agent that has not reported yet", func(t *testing.T) {
		idle := New(ModelConfig{Roster: roster()})
		assert.Equal(t, []string{"waiting for codex..."}, idle.agentLinesAt(2))
	})

	t.Run("a tab past the roster", func(t *testing.T) {
		assert.Equal(t, []string{"no such agent"}, m.agentLinesAt(9))
	})
}

func TestModel_agentLines_spansBrokenByTheWrap(t *testing.T) {
	indent := strings.Repeat(" ", len("16:02:11 "))
	wrapped := func(t *testing.T, tab int, text string) []string {
		t.Helper()
		m := feed(t, New(ModelConfig{Roster: roster()}), tea.WindowSizeMsg{Width: 60, Height: 24})
		m = feed(t, m, event(pipeline.EventAgentActivity, roster()[tab-1].Name, text))
		return m.agentLinesAt(tab)
	}

	t.Run("emphasis is closed and re-opened on every row", func(t *testing.T) {
		lines := wrapped(t, 1, "the **watchdog never sees the rollout file because the tee is opened late** and so it stalls")
		require.Len(t, lines, 2)
		assert.True(t, strings.HasSuffix(lines[0], ansiBoldOff), "the first row closes bold: %q", lines[0])
		assert.True(t, strings.HasPrefix(lines[1], indent+ansiBoldOn), "the continuation re-opens it: %q", lines[1])
		assert.True(t, strings.HasSuffix(lines[1], ansiBoldOff+" and so it stalls"), "the plain tail stays plain: %q", lines[1])
	})

	t.Run("a code span is closed and re-opened on every row", func(t *testing.T) {
		lines := wrapped(t, 2, "reading `app/pipeline/find.go app/pipeline/synthesis.go app/pipeline/verify.go` now")
		require.Len(t, lines, 3)
		assert.Contains(t, lines[0], "reading "+ansiCodeOn+"app/pipeline/find.go", "the span opens on the first row")
		assert.True(t, strings.HasSuffix(lines[0], ansiCodeOff), "the first row closes it: %q", lines[0])
		assert.Equal(t, indent+ansiCodeOn+"app/pipeline/synthesis.go app/pipeline/verify.go"+ansiCodeOff, lines[1],
			"the continuation re-opens it and the span closes there")
		assert.Equal(t, indent+"now", lines[2], "the plain tail stays plain")
	})

	t.Run("a row that leaves nothing open is left alone", func(t *testing.T) {
		lines := wrapped(t, 2, "plain prose long enough to wrap past the sixty column pane with **bold** at its end")
		require.Len(t, lines, 2)
		assert.NotContains(t, lines[0], ansiBoldOn, "%q", lines[0])
		assert.Equal(t, indent+"column pane with "+ansiBoldOn+"bold"+ansiBoldOff+" at its end", lines[1])
	})
}

func TestModel_focusedAt(t *testing.T) {
	m := New(ModelConfig{Roster: roster()})

	assert.Nil(t, m.focusedAt(0), "tab 0 is the combined view, which belongs to no agent")
	assert.Equal(t, "bugs+impl", m.focusedAt(1).spec.Name)
	assert.Nil(t, m.focusedAt(3))
}

// both behaviors are exercised past their no-op form: short plain text at the default width exercises
// neither the markdown rendering nor the wrapping, and passes unchanged with both removed.
func TestModel_agentLines_rendersAndWraps(t *testing.T) {
	m := feed(t, New(ModelConfig{Roster: roster()}), tea.WindowSizeMsg{Width: 60, Height: 24})
	m = feed(t, m,
		event(pipeline.EventAgentActivity, "bugs+impl",
			"checking `app/executor/rollout.go` because **the watchdog** cannot see the rollout at all"),
	)
	lines := m.agentLinesAt(1)
	require.Greater(t, len(lines), 1, "the entry is longer than the pane, so it wraps")
	assert.NotContains(t, strings.Join(lines, ""), "`", "the backticks are rendered, not shown")
	assert.NotContains(t, strings.Join(lines, ""), "**", "and so is the emphasis")
	assert.Contains(t, strings.Join(lines, ""), ansiCodeOn+"app/executor/rollout.go"+ansiCodeOff)

	for _, l := range lines {
		assert.LessOrEqual(t, lipgloss.Width(l), 60, "no row runs past the terminal")
	}
	assert.Contains(t, strings.Join(strings.Fields(strings.Join(lines, " ")), " "),
		"cannot see the rollout at all", "and the tail survives rather than being clipped")

	t.Run("a forensic pane is the last place to lose the end of a line", func(t *testing.T) {
		// it is where a reader went looking for the detail
		assert.NotContains(t, lines[0], "...", "wrapped, never truncated with an ellipsis")
	})
}
