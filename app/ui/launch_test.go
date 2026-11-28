package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/umputun/revmux/app/pipeline"
)

func launchFixture() pipeline.Launch {
	return pipeline.Launch{
		Task: "pr-123", Run: "01-initial",
		Profile: pipeline.LaunchPrompt{Name: "comprehensive", Layer: "user",
			Source: "/home/u/.config/revmux/prompts/profiles/comprehensive.md"},
		Stages: []pipeline.LaunchPrompt{
			{Name: "synthesis", Runner: "claude/opus", Layer: "project", Source: "/work/repo/.revmux/prompts/synthesis.md"},
			{Name: "verify", Runner: "claude/opus", Layer: "embedded"},
		},
		Agents: []pipeline.LaunchAgent{
			{Name: "bugs+impl", Runner: "claude/opus:xhigh", Lenses: []string{"bugs", "impl"}},
			{Name: "codex", Runner: "codex/gpt-5.6-sol", Lenses: []string{"adversarial"}},
		},
	}
}

func TestDisplayRoots_Items(t *testing.T) {
	roots := DisplayRoots{CWD: "/work/repo", Home: "/home/u"}

	t.Run("lays the record out as the approved block", func(t *testing.T) {
		assert.Equal(t, [][]string{
			{"── pr-123/01-initial ──"},
			{"profile    comprehensive  user", "~/.config/revmux/prompts/profiles/comprehensive.md"},
			{"synthesis  claude/opus    project", "./.revmux/prompts/synthesis.md"},
			{"verify     claude/opus    embedded"},
			{"bugs+impl  claude/opus:xhigh  bugs, impl"},
			{"codex      codex/gpt-5.6-sol  adversarial"},
		}, roots.Items(launchFixture()))
	})

	t.Run("a skipped stage keeps its origin and an overridden lens follows the roster", func(t *testing.T) {
		l := launchFixture()
		l.Stages[1] = pipeline.LaunchPrompt{Name: "verify", Skipped: true, Layer: "project", Source: "/work/repo/.revmux/prompts/verify.md"}
		l.Lenses = []pipeline.LaunchPrompt{{Name: "bugs", Layer: "project", Source: "/work/repo/.revmux/lenses/bugs.md"}}

		items := roots.Items(l)
		assert.Equal(t, []string{"verify     skipped        project", "./.revmux/prompts/verify.md"}, items[3])
		assert.Equal(t, []string{"lens       bugs           project", "./.revmux/lenses/bugs.md"}, items[len(items)-1])
	})

	t.Run("control characters in a path or name never reach the terminal", func(t *testing.T) {
		l := launchFixture()
		l.Run = "01\x1b[2J"
		l.Profile.Source = "/elsewhere/a\nb.md"

		items := roots.Items(l)
		for _, item := range items {
			for _, row := range item {
				assert.NotContains(t, row, "\x1b")
				assert.NotContains(t, row, "\n")
			}
		}
		assert.Equal(t, "/elsewhere/a�b.md", items[1][1])
	})
}

func TestDisplayRoots_short(t *testing.T) {
	tests := []struct {
		name  string
		roots DisplayRoots
		path  string
		want  string
	}{
		{name: "under cwd", roots: DisplayRoots{CWD: "/home/u/repo", Home: "/home/u"}, path: "/home/u/repo/.revmux/x.md", want: "./.revmux/x.md"},
		{name: "under home only", roots: DisplayRoots{CWD: "/work/repo", Home: "/home/u"}, path: "/home/u/.config/x.md", want: "~/.config/x.md"},
		{name: "outside both", roots: DisplayRoots{CWD: "/work/repo", Home: "/home/u"}, path: "/etc/revmux/x.md", want: "/etc/revmux/x.md"},
		{name: "a sibling sharing a prefix", roots: DisplayRoots{CWD: "/work/repo"}, path: "/work/repo2/x.md", want: "/work/repo2/x.md"},
		{name: "no roots", roots: DisplayRoots{}, path: "/home/u/x.md", want: "/home/u/x.md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.roots.short(tt.path))
		})
	}
}
