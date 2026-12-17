package prompt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRunner(t *testing.T) {
	tests := []struct {
		name, in string
		want     Runner
	}{
		{"binary alone", "claude", Runner{Executor: "claude"}},
		{"binary and model", "claude/opus", Runner{Executor: "claude", Model: "opus"}},
		{"the whole triple", "codex/gpt-5.6-sol:high", Runner{Executor: "codex", Model: "gpt-5.6-sol", Effort: "high"}},
		{"binary and effort", "codex:xhigh", Runner{Executor: "codex", Effort: "xhigh"}},
		{"agy triple", "agy/gemini-4-neon:high", Runner{Executor: "agy", Model: "gemini-4-neon", Effort: "high"}},
		// opencode's own model string is provider/model, so the first slash leaves it whole
		{"opencode triple", "opencode/openrouter/deepseek/deepseek-v4-flash:high",
			Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash", Effort: "high"}},
		// opencode's model ids carry colons of their own, so only an effort word is split off
		{"opencode colon model", "opencode/ollama/qwen3:8b", Runner{Executor: "opencode", Model: "ollama/qwen3:8b"}},
		{"opencode colon model and effort", "opencode/openrouter/qwen/qwen3-coder:free:high",
			Runner{Executor: "opencode", Model: "openrouter/qwen/qwen3-coder:free", Effort: "high"}},
		{"empty is empty", "", Runner{}},
		{"surrounding space", "  claude/opus:low  ", Runner{Executor: "claude", Model: "opus", Effort: "low"}},
		// split on the first slash, so a model whose own name carries one arrives intact
		{"model containing a slash", "codex/vendor/model-1", Runner{Executor: "codex", Model: "vendor/model-1"}},
		{"model containing a dot and dashes", "codex/gpt-5.6-sol", Runner{Executor: "codex", Model: "gpt-5.6-sol"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRunner(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseRunner_Errors(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"unknown binary", "gemini/pro", `unknown executor "gemini"`},
		// one way to say "the binary's default model", not two
		{"trailing slash", "claude/", "no model after the slash"},
		{"trailing slash with effort", "claude/:high", "no model after the slash"},
		{"model with no binary", "opus", `unknown executor "opus"`},
		{"empty binary", "/opus", `unknown executor ""`},
		// folding it into the model name would leave a typo nobody notices until the run behaves oddly
		{"misspelled effort", "claude/opus:hgih", `unknown effort "hgih"`},
		{"effort where a model belongs", "claude:opus", `unknown effort "opus"`},
		// the opencode exception needs a model: the bare binary has no model id to carry a colon
		{"opencode bare binary with bad effort", "opencode:hgih", `unknown effort "hgih"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseRunner(tt.in)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// a model belongs to a binary, so inheriting one across binaries is how `opus` reaches codex
func TestRunner_or(t *testing.T) {
	base := Runner{Executor: "claude", Model: "opus", Effort: "high"}

	t.Run("nothing of its own takes the fallback whole", func(t *testing.T) {
		assert.Equal(t, base, Runner{}.or(base))
	})

	t.Run("the same binary fills in what it omits", func(t *testing.T) {
		assert.Equal(t, base, Runner{Executor: "claude"}.or(base))
		assert.Equal(t, Runner{Executor: "claude", Model: "sonnet", Effort: "high"},
			Runner{Executor: "claude", Model: "sonnet"}.or(base))
	})

	t.Run("a different binary never inherits the model", func(t *testing.T) {
		assert.Equal(t, Runner{Executor: "codex", Effort: "high"}, Runner{Executor: "codex"}.or(base))
		assert.Equal(t, Runner{Executor: "codex", Model: "gpt-5.6-sol", Effort: "low"},
			Runner{Executor: "codex", Model: "gpt-5.6-sol", Effort: "low"}.or(base))
	})

	t.Run("effort carries across binaries, since it belongs to neither model", func(t *testing.T) {
		assert.Equal(t, "high", Runner{Executor: "codex"}.or(base).Effort)
	})
}
