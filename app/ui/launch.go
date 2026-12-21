package ui

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"

	"github.com/umputun/revmux/app/pipeline"
)

// DisplayRoots shortens the paths in a launch block for a reader: under CWD to ./ and under Home to ~/.
// An empty root shortens nothing, so a path whose root could not be read stays absolute.
type DisplayRoots struct {
	CWD  string
	Home string
}

// launchRow is one record row before layout: a label column, a value column, and a trailing column that
// is the layer for a prompt and the lens list for an agent.
type launchRow struct {
	label, value, tail, source string
}

// Items lays a launch record out as the block both renderers print, one item per record row. A prompt a
// disk layer supplied carries its path as a second row. Every field passes through VisibleText, so a path
// holding a control character cannot split the block or reach the terminal as a sequence.
func (d DisplayRoots) Items(l pipeline.Launch) [][]string {
	prompts := make([]launchRow, 0, 1+len(l.Stages))
	prompts = append(prompts, launchRow{label: "profile", value: l.Profile.Name, tail: l.Profile.Layer, source: l.Profile.Source})
	for _, st := range l.Stages {
		value := st.Runner
		if st.Skipped {
			value = "skipped"
		}
		prompts = append(prompts, launchRow{label: st.Name, value: value, tail: st.Layer, source: st.Source})
	}
	agents := make([]launchRow, 0, len(l.Agents))
	for _, a := range l.Agents {
		agents = append(agents, launchRow{label: a.Name, value: a.Runner, tail: strings.Join(a.Lenses, ", ")})
	}
	lenses := make([]launchRow, 0, len(l.Lenses))
	for _, lens := range l.Lenses {
		lenses = append(lenses, launchRow{label: "lens", value: lens.Name, tail: lens.Layer, source: lens.Source})
	}

	labelW := 0
	for _, r := range slices.Concat(prompts, agents, lenses) {
		labelW = max(labelW, lipgloss.Width(VisibleText(r.label)))
	}
	promptW, agentW := d.valueWidth(slices.Concat(prompts, lenses)), d.valueWidth(agents)

	out := make([][]string, 0, 1+len(prompts)+len(agents)+len(lenses))
	out = append(out, []string{"── " + VisibleText(l.Task) + "/" + VisibleText(l.Run) + " ──"})
	for _, r := range prompts {
		out = append(out, d.item(r, labelW, promptW))
	}
	for _, r := range agents {
		out = append(out, d.item(r, labelW, agentW))
	}
	for _, r := range lenses {
		out = append(out, d.item(r, labelW, promptW))
	}
	return out
}

func (d DisplayRoots) item(r launchRow, labelW, valueW int) []string {
	head := d.pad(VisibleText(r.label), labelW) + "  " + d.pad(VisibleText(r.value), valueW) + "  " + VisibleText(r.tail)
	rows := []string{strings.TrimRight(head, " ")}
	if r.source != "" {
		rows = append(rows, VisibleText(d.short(r.source)))
	}
	return rows
}

// short tries CWD before Home: a checkout usually sits under home, and ./ is the more specific of the two.
func (d DisplayRoots) short(path string) string {
	for _, root := range []struct{ dir, mark string }{{d.CWD, "."}, {d.Home, "~"}} {
		if root.dir == "" {
			continue
		}
		if rel, err := filepath.Rel(root.dir, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return root.mark + string(filepath.Separator) + rel
		}
	}
	return path
}

func (DisplayRoots) valueWidth(rows []launchRow) int {
	w := 0
	for _, r := range rows {
		w = max(w, lipgloss.Width(VisibleText(r.value)))
	}
	return w
}

func (DisplayRoots) pad(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// VisibleText replaces every control character in one line of text, so an escape sequence in it is
// printed and never runs in the terminal.
func VisibleText(text string) string { return replaceControls(text, "") }

// VisibleDocument is VisibleText for text of several lines: it keeps the tabs and the line breaks, a
// Windows one as a plain one.
func VisibleDocument(text string) string {
	return replaceControls(strings.ReplaceAll(text, "\r\n", "\n"), "\n\t")
}

func replaceControls(text, keep string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !strings.ContainsRune(keep, r) {
			return unicode.ReplacementChar
		}
		return r
	}, text)
}
