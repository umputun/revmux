package prompt

import (
	"fmt"
	"slices"
	"strings"
)

// Runner is one authored `model:` value, resolved: which binary, which of its models, and how hard it
// thinks. One field carries all three because they are not independent — `opus` means nothing to codex,
// so separate fields let a file declare a pairing that cannot run.
type Runner struct {
	Executor string
	Model    string
	Effort   string
	// inheritedEffort marks an Effort carried over from another binary rather than written on a layer of
	// this one. A stage resolves through two merges, the first's result feeding the second, and only an
	// effort written for this binary may replace the #variant of the opencode model it inherits.
	inheritedEffort bool
}

// parseRunner reads `<executor>[/<model>][:<effort>]` — `claude`, `claude/opus:high`,
// `codex/gpt-6.2-sol`, `codex:high`. The executor is mandatory and closed, so the value validates
// itself; a trailing slash is rejected rather than accepted as a second spelling of the bare binary.
// It splits on the first slash, so a model name carrying one survives, and on the last colon, whose
// suffix must be a real effort — a typo'd `:hgih` is a load error, not part of the model name. opencode
// is the exception: its model ids carry colons of their own, so there a non-effort suffix is the model's.
// opencode also takes its own variant syntax, `opencode/provider/model#variant`, which stays in the model
// verbatim, since a variant is a per-model reasoning level that need not be an effort word (`#none`); it
// and an effort in one string would name the variant twice, so that pairing is a load error.
func parseRunner(s string) (Runner, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Runner{}, nil
	}

	out := Runner{}
	if i := strings.LastIndex(s, ":"); i >= 0 {
		switch effort := s[i+1:]; {
		case slices.Contains(efforts, effort):
			out.Effort, s = effort, s[:i]
		case strings.HasPrefix(s, executorOpencode+"/"):
			// opencode's own model ids carry colons (`ollama/qwen3:8b`, `openrouter/…:free`), so a suffix
			// that is no effort stays part of the model; a typo there fails at launch rather than at load
		default:
			return Runner{}, fmt.Errorf("unknown effort %q, want one of %v", effort, efforts)
		}
	}

	var found bool
	out.Executor, out.Model, found = strings.Cut(s, "/")
	// a trailing slash is a second spelling of the binary alone, and an accepted second spelling is one
	// nobody agrees on: `claude/` would inherit a fallback model or fall to the binary's default while
	// looking like it named one
	if found && out.Model == "" {
		return Runner{}, fmt.Errorf("no model after the slash in %q, write the binary alone for its default", s)
	}
	if !slices.Contains(executors, out.Executor) {
		return Runner{}, fmt.Errorf("unknown executor %q in %q, want one of %v", out.Executor, s, executors)
	}
	if out.Executor == executorOpencode {
		if err := out.checkVariant(); err != nil {
			return Runner{}, err
		}
	}
	return out, nil
}

// checkVariant validates opencode's `#variant` suffix: on a `provider/model`, at most one, never empty,
// and never beside an effort, which opencode would receive as a second variant on the same model.
func (r Runner) checkVariant() error {
	base, variant, found := strings.Cut(r.Model, "#")
	provider, model, _ := strings.Cut(base, "/")
	switch {
	case !found:
		return nil
	case provider == "" || model == "":
		// a variant belongs to a model; `opencode/#high` would run opencode's default model, and a stage
		// effort inheriting it would strip the suffix and leave no model at all
		return fmt.Errorf("opencode model %q wants provider/model before its #variant", r.Model)
	case variant == "" || strings.Contains(variant, "#"):
		return fmt.Errorf("opencode model %q wants exactly one non-empty #variant", r.Model)
	case r.Effort != "":
		return fmt.Errorf("opencode model %q names its variant with # and with :%s, write one of them", r.Model, r.Effort)
	}
	return nil
}

// variant reports whether the model carries opencode's own `#variant`.
func (r Runner) variant() bool {
	return r.Executor == executorOpencode && strings.Contains(r.Model, "#")
}

// or returns r with anything it omits taken from fallback. The executor is the one field that cannot be
// inherited piecemeal: an entry naming a binary brings its own model, or it would run the fallback's
// model on the wrong binary — the pairing this whole type exists to prevent.
//
// An opencode model carrying its own `#variant` is the exception to inheriting the effort: the variant
// already says how hard it thinks, so no effort is inherited onto it, and one carried over from another
// binary earlier in a chain is dropped once the model turns out to carry a variant. An effort written for
// this binary, on this layer or on a same-binary layer below it, is more specific than the variant on a
// model inherited from further down, and replaces that variant.
func (r Runner) or(fallback Runner) Runner {
	if r.Executor == "" {
		return fallback
	}
	if r.Executor != fallback.Executor {
		// a different binary: only the effort, which is not a property of either model, can carry over
		return r.inherit(fallback.Effort, true)
	}
	if r.Model == "" {
		r.Model = fallback.Model
		if r.Effort != "" && !r.inheritedEffort && r.variant() {
			r.Model, _, _ = strings.Cut(r.Model, "#")
		}
	}
	// the same binary: the effort keeps the provenance it had on the fallback
	return r.inherit(fallback.Effort, fallback.inheritedEffort)
}

// inherit takes effort when r has none and its model names no variant, recording whether it came from
// another binary, and drops one carried from another binary once a variant overrides it.
func (r Runner) inherit(effort string, crossed bool) Runner {
	switch {
	case r.variant():
		if r.inheritedEffort {
			r.Effort, r.inheritedEffort = "", false
		}
	case r.Effort == "" && effort != "":
		r.Effort, r.inheritedEffort = effort, crossed
	}
	return r
}
