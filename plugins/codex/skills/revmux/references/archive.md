# The archive: housekeeping and debugging

Read "Archive housekeeping" at Step 6 of `SKILL.md`, after the last round is presented, and "Debugging" when
a review looks wrong.

## Archive housekeeping

Every round keeps each agent's verbatim stream, so the archive grows by roughly half a megabyte per
round and revmux prunes nothing on its own. Check it once a session, after the last round is presented —
never between rounds, and in loop mode only after the loop exits.

```bash
revmux stats
```

`totals.size_mb` is the whole archive. Under **20MB**, say nothing and move on: disk has no place in a
report about findings. Over it, propose getting back to roughly **10MB**.

The proposal is oldest first by `last_run`, whole tasks, and never the task this session reviewed. Each
`tasks` entry carries the `id`, `description`, `rounds`, `size_mb` and `last_run` a choice is made from.

**A task with no `last_run` at all is not the oldest — it is undated**, and sorting it first offers up a
task whose rounds never completed ahead of ones that did. Order those by `id` after the dated ones, and
say in the option that they carry no completed round.

Ask one question with the harness's own question tool before anything is removed:

- the oldest tasks that together get under ~10MB as the first option, marked `(Recommended)`
- the single largest task as a second option, when the first is not already just that task
- keeping everything as the last option

Every option names the megabytes it frees and, for each task it removes, that task's `description` and
`rounds` — an option that says only "clean up old tasks", or names ids without saying what they
reviewed, is not a choice the user can weigh.

**Say what is lost in the question itself:** a removed task takes its rounds with it, so `revmux stats`
and self mode's corpus both shrink by that much evidence.

Then remove exactly what he picked, one call per task:

```bash
revmux cleanup --task <id>
```

It removes that task and prints what went. It is the only thing in revmux that deletes anything, and it
deletes only the task it is named: a path, a round name or a typo is an error that removes nothing, and
a task a running review still holds is refused. Never remove a task directory any other way, and never
widen the set he chose.

## Debugging a review that looks wrong

The archive is the round directory `revmux new` reported, beside the `input/` it was run against:

| question | where |
|---|---|
| why did this agent report nothing? | `agents/<name>.jsonl` |
| did an agent stall or get retried? | `events.jsonl`; a `<name>.retry.jsonl` means it did |
| did synthesis drop something? | `stages/1-found.json` vs `2-synthesized.json` |
| did verify reject wrongly? | `rejected` in `findings.json`, each with its `reason`; a round written before that field: `stages/2-synthesized.json` vs `3-verified.json` |
| what was this agent asked? | `prompts/agents/<name>.md` |
| which lens text, from which layer? | `manifest.json` |