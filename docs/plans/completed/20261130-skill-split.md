# Split the shipped SKILL.md into references

## Overview

- `.claude-plugin/skills/revmux/SKILL.md` and `plugins/codex/skills/revmux/SKILL.md` have bodies of 52862 and 53846
  bytes. Antigravity CLI (agy) loads only the first 24000 bytes of a skill body. Claude Code keeps only the first 5000
  tokens of an invoked skill after compaction. In both cases the later steps of the review workflow are missing.
- Move the text an agent needs at one moment into `references/`, and leave `SKILL.md` as dispatch plus the rules that
  must hold before any reference is read. The step numbers stay, because 26 pointers outside `SKILL.md` use them.
- The workflow rules are preserved for a user on Claude Code or Codex: checked by a rule inventory, and by live runs of a
  focused review, a fix with a re-review, the archive check and a question without a run.
- Motivated by https://github.com/umputun/revmux/discussions/68.

## Context (from discovery)

- Files involved: both `SKILL.md` files, `references/` in both trees (`invocation.md`, `present.md`, `pr.md`,
  `triage.md`, `loop.md`, plus new files), `.github/scripts/validate-codex-marketplace.py`, `Makefile`,
  `plugins/codex/README.md`, `CLAUDE.md`, `docs/backlog/skill-md-past-the-compaction-reattach-ceiling.md`.
- `references/` and `scripts/` must stay byte-identical across the trees (`make check-plugins`, `diff -r`). The two
  `SKILL.md` files differ in 20 hunks, all harness-specific: script paths, question tool, subagent spawning,
  Monitor/TaskStop against a yielded tail.
- Existing patterns: `references/present.md` (one place for a turn's shape), `references/triage.md` (a subagent brief
  in a reference, placeholder paths), `present.md`'s "the harness's own question tool".
- `invocation.md` already holds the profile table, the progress-feed rules, the overlay backends and overrides, so
  Steps 0, 3 and 4 of `SKILL.md` repeat parts of it.
- Measured on the section sizes: everything from Step 4 down moved, Step 2's brief moved and Step 0's rationale moved
  leaves 18094 (Claude) and 18608 (Codex) bytes, before any entry stub. Stubs for Steps 4 to 7, housekeeping, debugging
  and self mode, and the harness lines, are estimated at 5 to 6 KB, so the total is about 23.5 to 24.5 KB. The 23500
  limit needs the Step 3 tables moved as well; the 20000 target needs the rationale in the kept text cut.
- The documented limits for the split, from the Claude Code docs: references one level deep from `SKILL.md`, and a
  contents list in a reference over 100 lines. Codex and Antigravity document the same progressive disclosure.
- Codex 0.172.0 injects a 52 KB skill body whole; its own `cat` of the file loses the middle. Codex gains shorter
  point-of-use reads.

## Development Approach

- **testing approach**: Regular (code first, then tests). The only code is the validator's size check.
- complete each task fully before moving to the next
- make small, focused changes
- **CRITICAL: every task MUST include new/updated tests** for code changes in that task
- **CRITICAL: all tests must pass before starting next task** - no exceptions
- **CRITICAL: update this plan file when scope changes during implementation**
- run tests after each change
- maintain backward compatibility: no change to what a Claude Code or Codex review does, to the loop's pre-commit
  checks, or to the question fallbacks

## Code-Quality Rules (HARD — verify against every task before marking complete)

These rules supplement project CLAUDE.md and are NOT optional. They are the gate for marking any task complete. If a rule is violated, the task is not done — refactor, re-test, then mark complete.

**Signatures (hard limits):**
- No function or method has 4+ parameters. `ctx context.Context` does not count toward the budget. If you need 4+, use an option struct (e.g., `type fooOpts struct { ... }`).
- No function or method has 4+ return values. Split the function into two single-purpose ones, or return a struct.
- Multiple adjacent same-type parameters (`oldLine, newLine int`) are a swap hazard — review whether they belong on a struct.

**Methods vs standalone helpers (project rule, hard):**
- If a function is called only from methods of a single struct, it MUST be a method on that struct. Calling pattern decides, not field access.
- Standalone helpers are reserved for: (a) constructors and entry points (`Parse...`, `New...`, `Decorate...`), (b) utilities shared by multiple unrelated types or by both standalone functions AND methods, (c) tiny cross-cutting helpers.
- Before adding any standalone helper, mentally walk its callers. If every caller is a method of one type, make the helper a method on that type.

**Visibility (private by default, hard):**
- Lowercase identifiers by default. Only export when an out-of-package caller exists.
- Exception (per CLAUDE.md): methods called by other structs in the same package CAN be exported for inter-component API clarity. This is the only exception. It does not extend to types, functions, constants, or variables.
- Before exporting any new identifier, grep for cross-package callers. If none, lowercase it.

**Comments (default: none, hard):**
- Default to writing no comments. Add one only when the WHY is non-obvious (a hidden invariant, a workaround, behavior that would surprise a reader).
- Exported items get godoc comments starting with the name. Unexported items get lowercase non-godoc comments — or no comment at all.
- Never describe WHAT the code does when the code itself is self-evident. Never write multi-paragraph comments on routine helpers.

**Per-task gate (before marking ANY checkbox complete):**
1. Formatter runs clean (`~/.claude/format.sh` or `gofmt -s -w` + `goimports -w`).
2. `golangci-lint run --max-issues-per-linter=0 --max-same-issues=0` reports zero issues.
3. `go test ./... -race` passes.
4. Scan the new code for the four rule classes above. Specifically:
   - Grep new function signatures: `grep -nE '^func.*\(.*,.*,.*,.*\)' app/<path>/*.go` — any hit with 4+ comma-separated params (excluding `ctx`) is a violation. Same for the return-value side.
   - For every new standalone helper, `grep -rn 'helperName(' --include='*.go'` and confirm at least one caller is NOT a method of a single type. If all callers are methods of one type, convert.
   - For every new exported identifier, grep cross-package. If no out-of-package hit, lowercase it.
5. Only after 1–4 pass: mark the task complete.

If a previous task shipped a violation (spotted later by user, reviewer, or yourself): fix it in the next commit BEFORE starting the next task. Do not let violations accumulate.

**Project-specific gate (this plan changes no Go):** `CLAUDE.md` requires `make lint`, never the `golangci-lint` line by
itself, so gate item 2 above is read as `make lint`, and the Go scans in items 3 and 4 have nothing to match. Every task
also runs `make test-scripts` and `make check-plugins`; tasks 2 and 3 add `make test`.

## Testing Strategy

- **unit tests**: the size check gets a test script, `.github/scripts/test-validate-codex-marketplace.sh`, run by
  `make test-scripts` and the CI `lint-scripts` job. It copies what the validator reads into a temp tree.
- **rule inventory**: one pass over the old `SKILL.md`, every rule listed with where it ends up. It is an artifact in
  the scratchpad, not a committed file.
- **live runs**: an agy, a Claude Code and a Codex session with the new skill, in a throwaway repository.

## Progress Tracking

- mark completed items with `[x]` immediately when done
- add newly discovered tasks with ➕ prefix
- document issues/blockers with ⚠️ prefix
- update plan if implementation deviates from original scope

## Solution Overview

- **Cut line.** `SKILL.md` keeps what an agent must obey before it reads a reference: activation, answering questions,
  non-negotiables 0 to 6, and for each step a short entry with the harness-specific lines, the order constraints and
  a "read this before acting" link naming the subsection. A step whose reference cannot be read stops there, before
  the action it governs.
- **Order constraints that stay in SKILL.md**: first resolve the scope (git only), then the trust check (trusted binary,
  cwd, roots), then the profile lookup, then preflight; keep the resolved cwd, binary and roots through prep and launch;
  Step 2 stops before launch on a missing round or an unresolved refusal; Step 4 picks the mode, waits for the real
  completion, keeps stdout separate and stops the watcher; Step 6 asks before fixing; Step 7 repeats the rules check;
  nothing is deleted or posted without consent.
- **Step 0 keeps an early pointer to the profile subsection**, since Step 3's tables move to `invocation.md`. It checks
  the exact profile and the active `--lenses`, `--no-synthesis` and `--no-verify` flags, and rechecks when the profile
  is chosen after an initial default preflight.
- **Step 5's stub is explicit**: exit code first, archive recovery when writing stdout failed, degraded sources before
  findings. The same-round against new-round retry rule stays with it.
- **Step 2's brief stays a parent handoff.** The parent reads `round.md`, fills the placeholders and sends the whole
  brief. The subagent does not read the installed reference itself.
- **Harness-neutral references.** Moved text names no harness tool as a directive (the existing example strings in
  `present.md:73` and `invocation.md:649` are not directives). Where a step asks, `SKILL.md` says how in this
  harness, including the Codex fallback.
- **Trim what stays.** Rationale an agent cannot act on is cut from the kept text in this change, with the list below.
  Moved text stays intact: only harness-neutral substitutions, fixed pointers, merged true duplicates and navigation
  change it. Broader editing of the moved briefs, tables and examples is not in this change.
- **Order for the re-attach limit.** Activation, non-negotiables, the order constraints and every step stub come first.
  "Answering questions" and the housekeeping, debugging and self-mode entries come last. The body passes only when all
  of it is re-attached, since housekeeping and self mode are supported routes.
- **Direct links.** `SKILL.md` links every required reference at its point of use. No required read is found only through
  another reference; `loop.md:57-60` stay as cross-references. A reference this change edits or creates over 100
  lines gets a short contents list near the top: `invocation.md`, `triage.md`, `loop.md`, `pr.md`, and any new one.
- **Bounded reads.** Pointers into `invocation.md` name the subsection, because the file is about 700 lines. A one-time
  grep checks each named heading exists.
- **New stop.** A step whose reference cannot be read stops before its action. It is a failure mode that did not exist
  before, and it only replaces acting without the rules.
- **Loop unchanged.** `loop.md` keeps its own pre-commit checks and cumulative scope. Importing Step 7 whole would
  widen unattended edits.

## Decisions carried from the draft

| draft decision (`/tmp/rr-revmux-68-split-design.md`) | status | reason |
|---|---|---|
| body at or under 20000 bytes, hard check 23500 | changed | 20000 is the working target, 23500 the enforced limit |
| Step 2's brief to `round.md`, parent hands it over | kept | no behavior change, no sandbox dependency |
| the two paragraphs on why Step 2 is delegated, to `round.md` | changed | the timing history is cut from the entry stub; the paragraphs move as they are |
| Step 7 whole to `fix.md` | changed | separate headings for the checks, opening the next round and the re-review profile, so `loop.md:57-60` point at the last two |
| the forbidden-name grep over `references/` | kept | in task 1, with `present.md:73` as the expected hit |
| moved text word for word, kept text untouched | changed | kept text is cleaned; moved text stays intact |
| no Go change, no agy packaging, no third tree | kept | same scope |
| `plugins/codex/README.md`, README and `site/` updates | kept | task 2 and task 3 |
| live runs in agy, Claude Code and Codex | changed | the Claude run compares the re-attached text and continues through a fix |
| `loop.md` step 2 pointing at `fix.md` | dropped | broadens autonomous edits and contradicts the peer's condition |
| housekeeping and debugging to `archive.md`, self mode to `self.md` | kept | each is read only at its own entry |
| Step 6's outcome table and tag format to `present.md` | kept | scoped to code review, since triage reads that file too |
| Step 0 rationale, install block and worktree notice, Step 4 overlay and override list to `invocation.md` | kept | `invocation.md` already covers the overlay |
| example sessions to `examples.md` or dropped | dropped | the steps and references already carry the rules; any unique fact moves to its step |
| Step 3's two tables kept in `SKILL.md` | changed | the profile table is in `invocation.md` already; the user-words mapping moves beside it |
| sentence-by-sentence equality check | changed | replaced by a one-time rule inventory and a link review; an equality check cannot tell removed duplicates from lost rules |
| backlog item `skill-md-past-the-compaction-reattach-ceiling` | kept | deleted in task 3, after the re-attach result is measured |

## Technical Details

- Size check: raw UTF-8 body bytes after the closing front-matter delimiter, whitespace preserved, for both `SKILL.md`
  files. Failure names the file, the size and the limit. No tokenizer dependency.
- `BODY_LIMIT = 23500`, beside the existing constants, with one comment giving the reason (agy loads 24000).
- The claim for Claude compaction (5000 tokens) is verified live, not computed.

## What Goes Where

- **Implementation Steps** (`[ ]` checkboxes): skill text, references, validator, docs, live checks run in this session.
- **Post-Completion** (no checkboxes): the plugin version bump and the reply on discussion #68.

## Implementation Steps

### Task 1: Move the step text into references and rewrite both SKILL.md files

**Files:**
- Create: `.claude-plugin/skills/revmux/references/round.md`
- Create: `.claude-plugin/skills/revmux/references/fix.md`
- Create: `.claude-plugin/skills/revmux/references/archive.md`
- Create: `.claude-plugin/skills/revmux/references/self.md`
- Create: `plugins/codex/skills/revmux/references/round.md`
- Create: `plugins/codex/skills/revmux/references/fix.md`
- Create: `plugins/codex/skills/revmux/references/archive.md`
- Create: `plugins/codex/skills/revmux/references/self.md`
- Modify: `.claude-plugin/skills/revmux/SKILL.md`
- Modify: `plugins/codex/skills/revmux/SKILL.md`
- Modify: `.claude-plugin/skills/revmux/references/{invocation,present,triage,loop,pr}.md`
- Modify: `plugins/codex/skills/revmux/references/{invocation,present,triage,loop,pr}.md`

- [x] write the rule inventory of both old `SKILL.md` files (every rule, gate, default and exception, with line,
  including Codex's yielded waiter and cleanup and its question fallback, and Step 0.5's profile consent and skip cases)
  to `/tmp/rr-revmux-68-inventory.md`, and mark where each ends up
- [x] create the four references from the moved text, harness-neutral, with the placeholder form `triage.md` uses for
  resolved paths; `fix.md` gets separate headings for the pre-commit checks, opening the next round and the re-review
  profile
- [x] cut the kept text to the agreed list (line numbers of the old Claude file): 10-21 one sentence on who does what;
  55-69 and 74-91 the repeated explanations, keeping every decision, exit code, separate stream, background and event
  rule, the trust rule and its PR exception, and the helper flag differences; 151-165 and 195-221 the explanations,
  keeping consent and skip cases, the pinned shortstat, the staged and path exceptions, the probe order and who asks;
  225-244 and 333-342 the tool-call count, timing history and stall argument; 358-389 and 410-442 the "otherwise they
  sit" and "user turns off" lines, keeping the three announcements, the event cadence, no idle heartbeat and the
  watcher cleanup
- [x] move Step 6's outcome table and tag format into `present.md` under a code-review heading, and the Step 0
  rationale, install block and worktree notice, Step 3's user-words mapping and Step 4's repeated prose into
  `invocation.md`
- [x] rewrite both `SKILL.md` files as dispatch plus the order constraints above, stubs and gates first; keep the seven
  non-negotiables and the step numbers; drop the example sessions, moving any fact found nowhere else into its step
- [x] add a contents list to each edited or new reference over 100 lines, and check by grep that every named heading and
  every reference path in `SKILL.md` exists
- [x] retarget every pointer inside the skill trees: `present.md:5` and `:74`, `triage.md:177-179`, `loop.md:99` and
  `:129`, the 26 "Step N" references
- [x] carry the launch-mode and completion rules into the PR and triage entries before their own launch examples
  (`triage.md:105-112` gives the command first today)
- [x] check each inventory entry against the new text; every entry is present, or is a duplicate already covered
- [x] grep both `references/` directories for
  `AskUserQuestion|Monitor|TaskStop|CLAUDE_SKILL_DIR|request_user_input|write_stdin|EnterPlanMode`; the only allowed hit is the
  example string at `present.md:73`; check "Agent" by eye
- [x] measure both assembled bodies with their pointers: at most 23500 bytes each, 20000 as the working target; the
  validator does not check this until task 2
- [x] run `make check-plugins`, `make lint-scripts` and `make test-scripts` - must pass before task 2

### Task 2: Enforce the body size and update the docs

**Files:**
- Modify: `.github/scripts/validate-codex-marketplace.py`
- Create: `.github/scripts/test-validate-codex-marketplace.sh`
- Modify: `Makefile`
- Modify: `plugins/codex/README.md`
- Modify: `CLAUDE.md`

- [x] add the body-size check for both trees (at most 23500 bytes after the closing delimiter), with the file, size and
  limit in the failure message; a missing or unterminated front matter fails naming the file
- [x] write the test script on one temp fixture: passes on the current tree, one failing run per tree with the previous
  file restored between cases, and the failure text names the file and the limit, so an unrelated validator failure
  cannot pass a negative case
- [x] use multibyte body text and a large front matter in the fixture: whole file over the limit with the body under it
  passes, characters under the limit with bytes over it fails; a body of exactly 23500 bytes passes and 23501 fails; an
  unterminated front matter fails
- [x] the test copies the validator itself into the temp tree's `.github/scripts/` and runs that copy, so no root
  parameter is added to the validator (its `ROOT` is `Path(__file__)`-relative)
- [x] add the test to `make test-scripts` and confirm `make lint-scripts` accepts it
- [x] update `plugins/codex/README.md`: the references list (lines 8-10) and the stale differences list (lines 60-65)
- [x] update `CLAUDE.md`: the Test bullet (line 36, every `test-*.sh` tests a skill script against a fake `revmux`),
  the profile sites (527-529, the profile table and the "the user says" mapping), the `task.md` sites (602-604, the step
  that writes it and the `paths.tasks` entry list), the absent-revmux block (639) and the references notes; update the
  `check-plugins` comment in the `Makefile` (63-65) and the validator's docstring, which list what is checked
- [x] run `make test`, `make lint`, `make check-plugins` - must pass before task 3

### Task 3: Verify with real sessions and fix the text they show to be wrong

**Files:**
- Modify: `docs/plans/20261130-skill-split.md`
- Modify: both `SKILL.md` files and the shared references, when a run shows a step an agent does not follow
- Delete: `docs/backlog/skill-md-past-the-compaction-reattach-ceiling.md`

- [x] make a throwaway repository under `/tmp` with a small change that has an obvious defect; use the `focused` profile
  in the initial smoke reviews, no profile argument in one initial review, and let Step 7 pick the re-review profile
- [x] for each harness use an isolated authenticated config, or disable the competing skill copies and marketplace cache
  for that session (Claude and agy symlinks resolve to the main checkout, the Codex link to the dot-files copy). Anything
  that changes a real profile is asked first
- [x] for each run record the active `SKILL.md` path, match its bytes to the worktree's, and check the references it
  opened come from the same package
- [x] agy: ask for a review by the interactive slash name and, separately, by plain words, with no hint to read the file;
  record whether local tool mappings were loaded, which references it opened and whether the round produced a report
  and reached the expected decision
- [x] Claude Code companion: run a review, compact after the prep step, and before the next disk read compare the
  re-attached skill block in the session JSONL with the installed body, last lines included. If it is clipped, shrink the
  body and repeat. Then continue and record the reference read, that it reaches the Step 6 question on the same round and
  that no second round was launched; go on through a fix and Step 7. Repeat once with compaction between launch and
  result. The 25000-token shared budget limits what this result proves
- [x] Codex: run a review the same way and confirm it reads the references by named subsection
- [x] record in this plan what each session did, including any reference an agent failed to open, and fix the text
  that caused it
- [x] delete the backlog item once the re-attached block matches the body
- [x] verify all requirements from Overview are met, and that no rule in the inventory is missing
- [x] run the full suite: `make test`, `make lint`, `make check-plugins`
- [x] update README.md and `site/` only where they list skill files; move this plan to `docs/plans/completed/`

### Task 3 results

Each run used a throwaway repo under `/tmp` (a 12-line Go change with obvious defects) and a copy of the package named
`revmuxsplit`, so an installed `revmux` could not be picked up by name. The active package was
`/private/tmp/rsplit-claude*/.claude/skills/revmuxsplit` for Claude Code, `/tmp/rsplit-agy*/.agents/skills/revmuxsplit` for
agy and `/private/tmp/rsplit-codex*/.agents/skills/revmuxsplit` for Codex, and every reference and script path in the
transcripts was inside its package. agy also lists the installed `revmux` by path in its skill list, which the records
cannot tell from opening it. Bodies of 18075 and 18846 bytes are the split at d7b29f4, 18166 and 18937 add the Step 6
clause, and the control is the tree at a2942d8. Each split copy was compared byte for byte with the worktree when made.
No profile was edited by hand; accepting the folder trust dialogs saved trust entries for the `/tmp` directories.

| run | body | request | result |
|---|---|---|---|
| Claude Code | 18075 | slash name, `focused` | compacted between launch and result, then again after round 02's preparation |
| Claude Code | 18166 | slash name, a question only | answered without a run, compacted |
| agy | 18075 | slash name, `focused` | report, full skeleton, question, archive check |
| agy | 18075 | plain words, no profile | chose `comprehensive`; same, with `SKILL.md` read by itself |
| Codex | 18846 | `$revmuxsplit`, `focused` | report, short turn without the decision block |
| Codex | 18937 | the same, after the Step 6 fix | list section and a verdict added, block still short |
| Codex, control | a2942d8 | the same | the full decision block was missing in the control too |

- **Compaction.** All three re-attached skill blocks contain the installed body exactly, last line included, with the
  skill path substituted: twice at 18075 bytes in the review, once at 18166 in the question-only session. The second
  was restored beside two other skills. The shared 25000-token budget was not filled, so this does not show what happens
  beside many large skills.
- **Claude Code after compaction.** It opened `output.md` and `present.md` at Steps 5 and 6, `fix.md` at Step 7 and
  `archive.md` at the end, asked for the re-review profile with `final` recommended, and launched each round once.
  In round 01 `/compact` was queued and ran after the launch. In round 02 the interrupt came when the preparation agent
  reported, so the compaction ran before the launch; the session checked the round was unclaimed and then launched it.
- **agy.** Opened `invocation.md` and `round.md` before preparing, `output.md`, `present.md` and `archive.md` at their
  steps, and delegated the preparation to a subagent. The local mapping in `agy/GEMINI.md` was loaded
  (`AskUserQuestion` means `ask_question`), so these runs do not show a stock agy. The subagent's file writes each asked
  for approval.
- **Codex.** Read `invocation.md` by section ranges and `round.md`, `present.md`, `output.md` and `archive.md` whole. It
  read `present.md` before preflight rather than at Step 6. The pre-split Step 6 named the decision block and the trim had
  dropped that, so both bodies name it again. The full decision block was missing in the control too, so the split did
  not introduce the omission. The run after the fix was still short of the full block, so the edit is an instruction
  improvement and not a demonstrated correction.
- **Codex reviewer under the Codex sandbox.** `adversarial` failed with `failed to initialize in-process app-server
  client: Operation not permitted` in all three Codex runs, the control included, so the split did not introduce it. No
  text in either version mentions it.
- **Found, not changed.** Two repos with the same task and round names write the same `/tmp/revmux-<id>-<run>.*`; the
  pre-split skill has the same names.

## Post-Completion

*Items requiring manual intervention or external systems - no checkboxes, informational only*

- The plugin version bump (`plugin.json` files and `marketplace.json`) is maintainer work.
- The reply to https://github.com/umputun/revmux/discussions/68 waits for this change; its "no date yet" sentence is
  updated before posting.

Smells pre-check: 4 items fixed before save (project gate note after the Go block, stale sites listed in task 2, harness-name grep in task 1, validator copied into the test tree)
