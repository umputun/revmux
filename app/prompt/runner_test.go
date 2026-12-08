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
		// opencode's own variant syntax stays in the model verbatim, a level outside the effort words included
		{"opencode native variant", "opencode/openrouter/deepseek/deepseek-v4-flash#high",
			Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash#high"}},
		{"opencode level that is no effort word", "opencode/openrouter/deepseek/deepseek-v4-flash#none",
			Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash#none"}},
		{"opencode colon model and variant", "opencode/ollama/qwen3:8b#thinking",
			Runner{Executor: "opencode", Model: "ollama/qwen3:8b#thinking"}},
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
		// a variant and an effort in one string would reach opencode as two variants
		{"opencode variant and effort", "opencode/openai/gpt-6-astra#high:low", "write one of them"},
		{"opencode empty variant", "opencode/openai/gpt-6-astra#", "exactly one non-empty #variant"},
		{"opencode two variants", "opencode/openai/gpt-6-astra#high#low", "exactly one non-empty #variant"},
		// a variant belongs to a model, and a bare one would run opencode's default model
		{"opencode variant with no model", "opencode/#high", "provider/model before its #variant"},
		{"opencode variant with no provider", "opencode//gpt-6-astra#high", "provider/model before its #variant"},
		{"opencode variant on a provider alone", "opencode/openai#high", "provider/model before its #variant"},
		{"opencode variant on a provider and a slash", "opencode/openai/#high", "provider/model before its #variant"},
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
		assert.Equal(t, Runner{Executor: "codex", Effort: "high", inheritedEffort: true}, Runner{Executor: "codex"}.or(base))
		assert.Equal(t, Runner{Executor: "codex", Model: "gpt-5.6-sol", Effort: "low"},
			Runner{Executor: "codex", Model: "gpt-5.6-sol", Effort: "low"}.or(base))
	})

	t.Run("effort carries across binaries, since it belongs to neither model", func(t *testing.T) {
		assert.Equal(t, "high", Runner{Executor: "codex"}.or(base).Effort)
	})

	// a #variant already says how hard the model thinks, so an inherited effort would be a second variant
	t.Run("an opencode variant takes no inherited effort", func(t *testing.T) {
		own := Runner{Executor: "opencode", Model: "openai/gpt-6-astra#xhigh"}
		assert.Equal(t, own, own.or(base), "from another binary")
		assert.Equal(t, own, own.or(Runner{Executor: "opencode", Model: "openai/gpt-6-sol", Effort: "high"}), "from opencode")
	})

	t.Run("an inherited opencode variant stays when nothing overrides it", func(t *testing.T) {
		profile := Runner{Executor: "opencode", Model: "openai/gpt-6-astra#xhigh"}
		assert.Equal(t, profile, Runner{Executor: "opencode"}.or(profile))
		assert.Equal(t, profile, Runner{}.or(profile))
	})

	t.Run("an effort written on the entry replaces an inherited variant", func(t *testing.T) {
		profile := Runner{Executor: "opencode", Model: "openai/gpt-6-astra#xhigh"}
		assert.Equal(t, Runner{Executor: "opencode", Model: "openai/gpt-6-astra", Effort: "high"},
			Runner{Executor: "opencode", Effort: "high"}.or(profile))
	})
}

// a stage resolves through two merges, so the first one's inherited effort must not pass for one the
// override wrote when the second merge hands it a model with its own variant
func TestRunner_or_stageChain(t *testing.T) {
	profile := Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash#xhigh"}
	stageFile := Runner{Executor: "claude", Model: "opus", Effort: "low"}

	t.Run("an effort carried from another binary keeps the profile's variant", func(t *testing.T) {
		got := Runner{Executor: "opencode"}.or(stageFile).or(profile)
		assert.Equal(t, "openrouter/deepseek/deepseek-v4-flash#xhigh", got.Model)
		assert.Empty(t, got.Effort, "the inherited low is dropped, never sent beside #xhigh")
	})

	t.Run("an effort the override wrote still replaces the variant", func(t *testing.T) {
		got := Runner{Executor: "opencode", Effort: "high"}.or(stageFile).or(profile)
		assert.Equal(t, Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash", Effort: "high"}, got)
	})

	t.Run("an opencode stage file's own effort replaces the profile's variant", func(t *testing.T) {
		want := Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash", Effort: "high"}
		stage := Runner{Executor: "opencode", Effort: "high"}
		assert.Equal(t, want, Runner{}.or(stage).or(profile),
			"the stage file is a layer above the profile, so what it wrote wins")
		assert.Equal(t, want, Runner{Executor: "opencode"}.or(stage).or(profile),
			"an override naming only the same binary passes the stage file's effort on as written")
	})

	t.Run("an effort carried across binaries stays carried through a same-binary layer", func(t *testing.T) {
		got := Runner{Executor: "opencode"}.or(Runner{Executor: "opencode"}.or(stageFile)).or(profile)
		assert.Equal(t, "openrouter/deepseek/deepseek-v4-flash#xhigh", got.Model)
		assert.Empty(t, got.Effort)
	})

	t.Run("without a variant the carried effort still applies", func(t *testing.T) {
		plain := Runner{Executor: "opencode", Model: "openrouter/deepseek/deepseek-v4-flash"}
		got := Runner{Executor: "opencode"}.or(stageFile).or(plain)
		assert.Equal(t, "low", got.Effort, "the variant exception must not change what effort does elsewhere")
	})
}
