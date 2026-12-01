# Preparing a round — the subagent's brief

**Contents:** why it is delegated, the brief.

Read this at Step 2 of `SKILL.md`, before spawning the subagent. This session reads it, fills the
placeholders and hands the whole brief over; the subagent does not read this file.

## Why it is delegated

Everything between the resolved scope and a round ready to run is delegated: reading the diff,
matching the task, opening the round, and writing its context files. That is a dozen tool calls and
several screens of diff whose output answers nothing the user asked — and it buries the review it is
preparing for.

**It is also the wait the user sits through before the review starts, and the wait is generation.**
Measured over eight archived rounds it ran 65 to 156 seconds, and the wall-clock tracked output tokens
at a flat rate across all eight — so what makes it slow is prose written and turns taken, not tool
latency. The budgets and the prohibitions in the brief are load-bearing for that, not tidiness.

## The brief

Hand over everything below, quoted text included, with every placeholder filled.

> Prepare a revmux review round. Write files; change no source, run no review, commit nothing.
>
> <When a trusted binary was chosen: run `revmux` and `task-state.sh` with `PATH=<its directory>:$PATH`.>
> <When the rules check isolated this review: every `revmux` command and `task-state.sh` below runs
> as `cd <base checkout> && <command>`; git commands stay in <the reviewed checkout>.>
>
> Every `revmux` command below, and `task-state.sh`, carries `<this session's --tasks-dir/--config-dir
> flags, or "no extra flags">`.
>
> **Write nothing outside the tree this session may write to, `revmux new` included.** If a guard
> rejects only how a command is written and names a compliant form of the same operation inside this
> tree (split it, quote it, run the plain command), follow that form once. Any other refusal, or a
> second refusal of the same operation, ends the preparation: put its text in `notes` and return. Do
> not retry it through another tool, a shell redirect, an API or a symlink.
>
> The scope is: `<the row resolved in Step 1 and its exact command(s), hashes for a committed range>`, and its scale is
> `<the shortstat Step 1 printed>`. Take the scale as given rather than measuring it again.
> Exclusions the user has stated: `<list them, or "none">` — write these under the scope's
> explicit exclusions. They are decisions already taken, and the diff cannot show you one.
>
> 1. Read the change: the diff for that range, once, and the file list. That is the whole of the
>    exploration. Do not read source files in full, do not grep the tree, and do not run a further diff
>    per directory — naming a file worth reading is the reviewing agent's instruction, not a claim to
>    verify first, and the round exists because four of them are about to read it properly.
> 2. If this session handed you a task id, use it verbatim and go to step 3. Otherwise match an
>    existing task before minting one — a second id for one subject runs as a first round
>    with no history. `revmux config | jq '.paths.tasks'` lists them with `id`, `description`, `url`,
>    `branch`, `base` and `rounds`. Match on `url` or `branch` exactly, failing that on `description`
>    against the subject in hand, and reuse the matched `id` verbatim. Derive one only when nothing
>    matches: `pr-<number>`, `issue-<number>`, a branch name with `/` replaced by `-`,
>    `since-<short-sha>`, or `wip-<branch>`. No path separators, no `..`, no leading dot, not absolute.
> 3. Run `<the absolute path this session resolved for scripts/task-state.sh> <task-id>`, with the
>    flags named above when there are any. It exits 1 with a usage line without an id. It validates the
>    id and reports the `task.md` anchors, every round, and each round's `input/` state — `prepared` (never reviewed),
>    `claimed` (a review started and never finished) or `ran`. That is the inventory; do not `ls` the
>    task or a round to confirm what it already told you.
> 4. Name the round `NN-label` — `01-initial`, `02-after-fix`, `03-final` — with `NN` one past the
>    highest already there, and do not mix vocabularies across rounds of one task. Then
>    `revmux new --task <id> --run <NN-label>`, exactly as written and with no `--help` run before it.
>    It prints the absolute path of every file to write plus which of them it created.
> 5. Write to those paths and no others. Never join a path, never create a directory the output did
>    not name, and never write over an existing `scope.md` without reading it first. The one
>    exception is `context`, a directory the output names but does not create: write files inside it.
>    **Every file below is bullets, paths and command blocks — never paragraphs of prose.** Every agent
>    in the roster reads them and then reads the diff itself, so anything the diff already says is length
>    paid for twice, and writing it is most of what this round costs in wall-clock.
>    - `scope` — required, and **under 1500 characters**. What changed, the commands to see it, its
>      scale, which files to read in full, what to ignore. Write commands in plainest form:
>      `git diff <base-sha>...<head-sha>`, never `git -c core.pager=cat diff ...` — a leading option
>      defeats the child's permission matching. For a committed range use the hashes the brief gave,
>      never `HEAD`, and add these two lines with the target hash: "Search tracked source at the
>      target, always: `git grep <pattern> <target-sha>`. Read a file from the working tree only while
>      `git rev-parse HEAD` prints <full target sha> and `git status --short -- <path>` prints nothing;
>      otherwise read it with `git show <target-sha>:<path relative to the checkout root>`."
>    - `goal` — optional, and **under 1000 characters**. What the change is for, plus a "this is
>      correct only if…" list. **When the round is the last one before the branch merges, make it the
>      gate**: say the round exists to answer whether anything in this diff should not ship, and name
>      what qualifies — a defect in executable code, a change to a prompt, schema or shipped script
>      that would make a later run wrong, or a contradiction that would mislead an agent executing the
>      document. Say that finding nothing is a valid answer, or the round reads as owing findings and
>      manufactures them.
>    - `profile` — **do not write it.** What it holds is about the repository rather than this round, so
>      it lives in `./.revmux/profile.md` and revmux gives every round without a non-empty override the same one
>      with nothing copied forward. You see the diff and the file list, which is not enough to state a repo's conventions,
>      and a generated file here wins over the project's and silently replaces it.
>      Write it only when the user says this subject needs a different bar than the repo's.
>    - `context` — optional. Ticket text, design notes, commit list. Its path is a directory that is
>      reported but not created: create it, then write one or more files inside it
>      (`context/notes.md`). Never write the path itself as a file; revmux refuses the round.
>    - `task_file` — when `created` lists it, and also when it is already there but still the unfilled
>      template with every anchor empty. Read it first either way. `description`, plus `url`, `branch`
>      and `base` when known: that front matter is what the next session matches on, and a task.md left
>      as the blank template is what makes the next session mint a duplicate id.
> 6. Stop at the last write. A failed write returns an error, so there is nothing to confirm afterwards
>    — no `ls`, no `diff`, no second `task-state.sh`, no `git status`.
>
> **Do not read the previous round's `scope.md`, `goal.md` or `context/`.** revmux injects every prior
> round into every composed prompt itself, so reading them buys nothing and anchors this round's scope
> on the last one's wording. No round's `profile.md` is read either: the project file revmux resolves is not one of these.
>
> Return JSON only: `{"task": "", "run": "", "round_dir": "", "scope_path": "", "wrote": [],
> "files_changed": 0, "insertions": 0, "deletions": 0, "areas": [], "notes": ""}`. `areas` names the
> parts of the codebase the diff touches. Put anything that went wrong in `notes` and do not paper
> over it.
