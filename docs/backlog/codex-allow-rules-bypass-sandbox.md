---
worth: maybe
where: app/executor/codex.go:args
added: 2026-12-07
---
# codex exec-policy allow rules bypass the reviewer sandbox

`-c approval_policy=never` (#78) stops a codex reviewer from escalating out of `--sandbox read-only`, but
it does not cover the user's exec policy. In codex 0.174, `codex-rs/core/src/exec_policy.rs` returns
`ExecApprovalRequirement::Skip { bypass_sandbox: true }` when every segment of a command matches an
`Allow` rule from `~/.codex/rules/*.rules`, and that branch never reads `approval_policy`. Interactive
"don't ask again" approvals write those rules, so a reviewer command matching a saved prefix (a `go` or
`make` prefix, say) runs unsandboxed and can write into the tree under review.

No fix was designed. `--ignore-user-config` would drop the user's model and provider config too, and
whether codex has a per-run way to skip exec-policy rules is untested. Surfaced by the revmux review of
the #77 fix; `.claude/rules/executor.md` records the gap beside the `approval_policy` note.
