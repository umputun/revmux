# Fixing findings and re-running

Read this at Step 7 of `SKILL.md`, when the user asks for fixes. `loop.md` points at the last two sections
only: the loop keeps its own pre-commit checks, its cumulative scope and no questions.

Contents: which findings to act on, before committing a fix, open the next round, pick the profile.

## Which findings to act on

1. Agree which findings to act on. An `immaterial` verdict means revmux already dismissed it — it is in
   its own list, not in `findings`. A `rejected` one is in `rejected` with the verifier's `reason`: it
   judged the finding not real, and the reason is what to check before overriding it.
2. Make the fixes.

## Before committing a fix

**Before committing a fix, do these three checks, in this order.**

**1. Sweep for the shape, not the site.** Name the defect the finding demonstrates as a *construct* —
"a switch over a three-value enum that only tests one end", "a sentence asserting a shape regardless of
the counts", "a phrase that must match a list beside it" — then grep the repo for that construct and fix
every occurrence in the same commit. Grep for the pattern rather than the literal string: a phrase
wrapped across a line break survives a search for the phrase.

This check exists because the other two cannot catch what it catches. Three times in one archived task
a fix landed at the site the finding quoted and left the identical defect elsewhere — once in a file
the same commit was already editing, once in the file beside it, and once **four lines below, inside
the same diff hunk**, in a commit whose own message stated the general rule. Knowing the rule does not
substitute for running the search.

**2. Enumerate what you touched.** Name the input space of the thing you changed and confirm every
member is handled *and* that a test tells them apart:

- an enum or a set of string constants — every value, and every transition between them if direction
  matters
- a struct being folded, copied or serialized — every field, not the ones the change was about
- a platform, a filesystem or an executor the code branches on — each branch
- an error class the code distinguishes — absent, unreadable, malformed, present-but-empty
- a ratio — that the numerator and the denominator are drawn from the same population

The recurring failure is not carelessness on many fronts. It is writing the fix for the case that
prompted it and a test pinning that same case, so the test cannot catch what was left out.

**3. Re-read the finding, then read your fix against it.** Fix the mechanism the finding names, not the
example it happens to use to illustrate it. A finding that says "the switch cannot express a change that
skips `minor`" is not answered by adding one more case to the switch.

Then run the tests and the linter. A fix that breaks the build is not committed.

## Open the next round

Open the next round on the same task and write its own `scope` — the fixes and the range they land
in. **That is Step 2's subagent again**, with the same one-line announcement, the task id it
already returned, every exclusion the earlier rounds carried, and a fresh `--shortstat` for the
fixes, over two `rev-parse` hashes when they are committed and over the working tree when not, so a re-review costs the session no more
output than the first round did — and the brief's step 2 is skipped outright, since the id is not in
question on a round of a task that already has rounds. On the session's own tree, run the rules
check again after resolving the new scope and before the subagent, keeping the task's first `M`
and tasks root. Run Step 4's `Bash` check with the new round's flags: a fix round can change the profile.
Then run the round, as Step 4 does when the rules check isolated it:

```bash
revmux --task <id> --run 02-after-fix --profile <picked> --no-tui \
 > /tmp/revmux-<id>-02-after-fix.json 2> /tmp/revmux-<id>-02-after-fix.log
```

revmux injects the prior rounds itself. **Do not paste prior findings into the scope** — it
duplicates the injection and anchors agents on conclusions they should re-derive.

A pull request re-reviewed after the author pushed is fetched again first, and carries `--workdir`
again: `references/pr.md`, step 6.

## Pick this round's profile

**Pick this round's profile from what the fixes touched, not from the round number.** A re-review is
not automatically smaller: round 1's findings may have been fixed by a redesign, and a narrower roster
cannot catch a regression in an area its lenses do not cover.

| the fixes were | profile |
|---|---|
| contained edits inside what round 1 flagged | `final` — `bugs+impl` is the fix-confirmation shape, and it reports nothing below major |
| spilled into tests or structure **the review has not seen** | `comprehensive` — that surface is genuinely new |
| documentation only | `final` — a doc fix is new prose, and `comprehensive` would review it |
| time-boxed, correctness only | `focused` |

**Default to `final` and make `comprehensive` argue for itself.** Across the archived rounds, roughly three quarters of
everything found is `minor` and minors never converge — they arrive at roughly three a round whatever
the gating count is doing, including on rounds where gating had already been zero twice over. `final`
reports nothing below major, and the re-review rounds run under it produced the shortest actionable
lists in the corpus. A fix that touched a test file is not by itself a new surface; the row above wants
a surface the review genuinely has not looked at.

The round-2 failure worth spending a roster on is a fix that does not address the finding, or addresses
it in the wrong place. That is the `impl` lens, which `focused` does not carry — so a re-review narrows
to `final` rather than to `focused`.

Documentation is the one surface a re-review does **not** widen to cover. Every other spill is code the
round before never looked at; a doc fix is a sentence this loop just wrote, and running the `docs` lens
over it produces a finding about that sentence round after round while the code stands still.

Ask with the harness's own question tool, the matching row first and marked `(Recommended)`.
Never narrow the roster silently: a user who does not notice gets a smaller review than the one he
thinks he asked for. Skip the question when he named a profile himself.
