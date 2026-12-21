package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// statusTable is one row per agent — name, state, elapsed, last activity — under the run header and
// a column heading, all of it inside a full-width rule.
func (m Model) statusTable() string {
	rows := make([]string, 0, len(m.agents)+4)
	rows = append(rows, m.clip(m.header()), m.rule(), m.clip(m.columns()))
	for _, a := range m.agents {
		rows = append(rows, m.clip(m.agentRow(a)))
	}
	rows = append(rows, m.rule())
	return strings.Join(rows, "\n")
}

// nameWidth is the widest agent name, so the columns line up whatever the roster is called.
func (m Model) nameWidth() int {
	width := len("AGENT")
	for _, a := range m.agents {
		width = max(width, lipgloss.Width(a.spec.Name))
	}
	return width
}

// columns labels the table. Muted, because it is chrome a reader stops seeing after the first glance.
func (m Model) columns() string {
	return m.style.muted.Render(fmt.Sprintf("%-*s  %-9s  %7s  %s", m.nameWidth(), "AGENT", "STATE", "TIME", "ACTIVITY"))
}

// agentRow is one agent's line. Each cell is painted separately and padded before it is painted: a
// color sequence has no display width, so padding a painted string counts the escape bytes as if they
// did and the columns drift apart by exactly the length of the sequence.
func (m Model) agentRow(a *agentState) string {
	name := a.spec.Paint(a.spec.Name + strings.Repeat(" ", m.nameWidth()-lipgloss.Width(a.spec.Name)))
	state := m.stateStyle(a.state).Render(fmt.Sprintf("%-9s", a.state))
	elapsed := m.style.muted.Render(fmt.Sprintf("%7s", a.runtime(m.now)))
	return name + "  " + state + "  " + elapsed + "  " + a.last
}

// header names the run and what it is doing. The findings count is the one number worth finding at a
// glance, so it carries the only accent on the line.
func (m Model) header() string {
	// degrades rather than being clipped: statusTable clips this line and the completion notice is the
	// rightmost thing on it, so the breakdown would push "complete, closing in 5s" off the edge
	for _, level := range m.headerLevels() {
		if line := m.headerLine(level); lipgloss.Width(line) <= m.view.width() {
			return line
		}
	}
	// narrower than the notice itself; clipping is the backstop under everything
	return m.clip(m.headerLine(headerParts{count: countNone}))
}

// headerLevels is the degrade ladder, widest first. The order is stated in .claude/rules/tui.md, and
// there is no breakdown-without-hint rung: it would only be reached at a width where the rung above it
// already fits. The hint rungs are built only for a live run rather than dropped later by headerLine —
// a rung whose distinguishing part its renderer discards is the rung below it spelled differently.
func (m Model) headerLevels() []headerParts {
	top := headerParts{identity: true, profile: true, stage: true, count: countFull}
	levels := []headerParts{top}
	if !m.done && m.ended == "" {
		levels[0].hint = true
		levels = append(levels, headerParts{identity: true, profile: true, stage: true, hint: true, count: countTotal})
	}
	return append(levels,
		headerParts{identity: true, profile: true, stage: true, count: countTotal},
		headerParts{profile: true, stage: true, count: countTotal},
		headerParts{stage: true, count: countTotal},
		headerParts{count: countTotal},
		headerParts{count: countNone},
	)
}

// how much of the findings count the header has room for.
const (
	countFull  = iota // 6 findings (0 critical, 1 major, 5 minor)
	countTotal        // 6 findings
	countNone
)

// headerParts is one level of header detail.
type headerParts struct {
	identity, profile, stage, hint bool
	count                          int
}

// headerLine builds the header at one level of detail.
func (m Model) headerLine(p headerParts) string {
	head := m.style.title.Render("revmux")
	if m.view.mode == modeInputs {
		head += m.style.muted.Render(" · inputs")
		if p.identity && m.cfg.Task != "" && m.cfg.Run != "" {
			head += m.style.muted.Render(" · " + m.visibleMetadata(m.cfg.Task) + "/" + m.visibleMetadata(m.cfg.Run))
		}
	}
	if p.profile && m.cfg.Profile != "" {
		head += m.style.muted.Render(" · " + m.visibleMetadata(m.cfg.Profile))
	}
	if p.stage && m.stage != "" {
		head += m.style.muted.Render(" · ") + m.stage
	}
	if m.found.total > 0 && p.count != countNone {
		count := m.found.String()
		if p.count == countTotal {
			count = strconv.Itoa(m.found.total) + " findings"
		}
		head += m.style.muted.Render(" · ") + m.countStyle().Render(count)
	}
	if p.hint {
		// q and esc are inert while this process's own review runs, so a reader who tries them sees a frame
		// that does not change and has nothing else on screen telling him why
		hint := " · ctrl+c to quit"
		if m.cfg.Attached {
			hint = " · q to detach"
		}
		head += m.style.muted.Render(hint)
	}
	return head + m.closing()
}

// closing is what the header says once the run is over: that it is over, and how to leave. A finished
// review otherwise looks identical to a stalled one — every row reads "done" and nothing moves. It sits
// outside the degrade ladder, where the live run's hint is droppable.
func (m Model) closing() string {
	if m.ended != "" {
		return m.style.muted.Render(" · ") + m.style.bad.Render(m.ended) + m.style.muted.Render(" · q to quit")
	}
	if !m.done {
		return ""
	}
	if m.exitIn > 0 {
		secs := strconv.Itoa(int(m.exitIn.Round(time.Second).Seconds()))
		return m.style.muted.Render(" · ") +
			m.style.warn.Render("complete, closing in "+secs+"s") +
			m.style.muted.Render(" · any key to stay")
	}
	return m.style.muted.Render(" · ") + m.style.ok.Render("complete") + m.style.muted.Render(" · q to quit")
}
