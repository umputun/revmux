---
worth: later
where: app/executor/codex.go:args
added: 2026-12-23
---
# codex effort is passed through the deprecated `-c` override

`args` passes the effort as `-c model_reasoning_effort=<level>`. Codex 0.180.0 (2026-12-23) added
`codex exec --effort <level>`, marks `-c` as deprecated in its help, and prints this on stderr for every
run that sets the old key:

    Warning: -c/--config for model_reasoning_effort is deprecated. Use --effort <LEVEL>.

The override still works and `codexStderr` drops the warning, so no user sees a symptom.

The fix is `--effort <level>` in `args` plus the expected argv in `TestCodex_args`. It waits because it
raises the minimum Codex version to 0.180.0: an unknown flag makes codex exit 2 before any model call, so
every codex agent with an effort would degrade, and every shipped profile that uses codex sets one.
revmux checks no codex version today, so the new minimum has to be stated in the docs and both skill trees.

`-c approval_policy=never` stays either way. `codex exec` 0.180.0 has no flag for the approval policy, and
its own approval warning still recommends the `--config` form.
