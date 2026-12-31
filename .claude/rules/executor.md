---
paths:
  - "app/executor/**"
---

## Executor — supervised subprocesses

Every rule below was learned by running these CLIs under supervision in anger.
They read like trivia until one of them bites, and each one costs a debugging session to rediscover.

### Verified `claude` CLI behavior

Measured directly against the real CLI. Do not re-derive, and do not assume any of it from documentation.

- `--json-schema` works together with `--output-format stream-json`.
  The model is forced through a `StructuredOutput` tool call,
  and the terminal `result` event carries a **pre-parsed `structured_output` object** alongside the raw `result` string.
  Read `structured_output`. Never scrape JSON out of prose, and never parse the `result` string when the object is present.
- **`--json-schema` takes the schema JSON itself as the argument value, never a path to a file holding it.**
  Passing a path fails immediately with `--json-schema is not valid JSON: JSON Parse error: Unrecognized token '/'`,
  and since a failed launch writes nothing to stdout, it looks exactly like an agent that produced no findings.
  `Request.Schema` therefore goes in as `string(req.Schema)`.
- The stream carries a typed `rate_limit_event`:
  `{"type":"rate_limit_event","rate_limit_info":{"status","resetsAt","rateLimitType","overageStatus"}}`.
  Use it. It is strictly better than matching error strings.
- The `result` event also carries per-model `usage`, `ttft_ms` and `permission_denials`.
  Read the token counts off `usage` — never estimate or recompute them.
- **`permission_denials` must be reported, and it is the one field whose absence is silent.**
  Each entry is `{tool_name, tool_use_id, tool_input}` — `tool_input.command` for a Bash denial.
  A refused tool call does not fail the agent: it writes a sentence in its own prose
  ("Bash is denied in this mode, so I'll work from the files directly") and continues with less,
  so the review narrows to whatever the permission layer allowed and still returns a full-looking
  report. Unread, the only trace is that sentence in one agent's scrollback.
  It goes out as `EventInfo`, for the same reason the codex banner does — it must not release the
  stagger gate. See `.claude/rules/pipeline.md`.
- **`--model` can be silently ignored.**
  A run with `--model haiku` actually executed `claude-sonnet-4-6`.
  Always read the model back from `modelUsage` in the result event and report what actually ran.
  A roster full of per-agent model pins is a claim, not a fact, until it is verified this way.
- **`--json-schema` makes the model silent unless the prompt asks otherwise, and that has to be asked for.**
  The schema forces every conclusion through a `StructuredOutput` tool call, so a review agent's text
  blocks come back all but empty and the run log is a wall of tool names with no sign of what is being
  investigated. Its thinking is no substitute: the blocks arrive with `thinking` empty and only a
  `signature`, so the plaintext never reaches the CLI at all. Text blocks are the only channel that
  carries what the agent is doing — `--include-partial-messages` streams bytes through the emit, but
  they are the answer being written, not commentary on it.
  Measured on one task with one schema, run twice: bare, 2 text blocks against 8 tool calls; with the
  narration instruction appended, 7 text blocks against 7 tool calls, same 8 findings. It costs
  nothing and it is the only way to get a claude agent to say what it is doing.
  That is `NarrationContract`, appended by the executor and exported so the archive records it —
  the same shape and the same reason as `CodexOutputContract`. Codex needs none of it; its reasoning
  arrives in the rollout.
- Even a trivial call carries substantial input tokens — system prompt, project instructions, skills listing.
  Worth reporting per agent, which is all revmux does with it.

### Flags every claude invocation carries

```
claude --print --output-format stream-json --verbose
       --model <m> --effort <e>
       --permission-mode auto
       --tools=Bash,Read,Grep,Glob,WebFetch,WebSearch   (the claude-tools knob; one argv element)
       --strict-mcp-config
       --setting-sources ""
       --disable-slash-commands
       --no-session-persistence
       --include-partial-messages
       --json-schema <findings schema>
       < prompt
```

- `--permission-mode auto` so a headless run never blocks on a permission prompt.
  **Not `dontAsk`, which was measured and is wrong here.** `dontAsk` denies anything that would have
  prompted, and revmux passes no `--allowedTools`, so every Bash call an agent makes is refused —
  including the `git diff` the whole design depends on, since `CLAUDE.md` has agents run diff commands
  themselves. The agent does not fail: it says "Bash is denied in this mode" and reads files instead,
  so a diff-scoped review silently becomes a whole-tree review with the delta guessed. Measured
  directly: `dontAsk` with no allowlist denies, `auto` allows.
- **The three context-trimming flags exist to cut what a reviewer carries before it reads anything**,
  and they reach only this child — a developer's own interactive claude session is untouched.
  `--tools` filters the built-in tool set down to the `claude-tools` list, by default the six a reviewer uses.
  A tool left out of it is absent rather than denied, so it leaves no `permission_denials` entry.
  Without `Bash` the agent cannot run the scope's `git diff`, guesses the delta and still returns a
  full-looking report, which is why SKILL.md Step 4 refuses such a launch.
  `--strict-mcp-config` with **no** `--mcp-config` drops every MCP server the user configured, along
  with the connect time each agent spent on them; no shipped prompt names an MCP tool.
  `--setting-sources ""` skips the user, local and project `settings.json` layers; the project one,
  under `--workdir`, is the checkout under review. Managed settings and `--settings` still apply.
  **That last one is a security boundary, not a trim.** With `project` selected, a PR that adds
  `.claude/settings.json` with a hook ran that hook on the reviewer's machine: measured on 2.1.162 and
  2.1.345, a `SessionStart` and a `UserPromptSubmit` hook in a never-trusted `/tmp` repo each touched a
  marker under `--print`, with no trust dialog in the way. With the empty selection neither ran, OAuth
  still authenticated, and the agent still read the checkout.
  **How much each saves is a property of the config, not of the flag**, so do not carry a per-flag
  breakdown here — on a config with no MCP servers the middle one saves nothing at all.
  One headline number, reproducible: 54,814 prompt tokens to 38,322 on the revmux tree, this machine's
  config, claude 2.1.260, 2026-09-04, measured with `--setting-sources project`.
  **`--setting-sources` does less than its name suggests**: it selects `settings.json` layers, and a
  `CLAUDE.md` is a memory file rather than a setting, so the agent still loads both the project and the
  user one. That is most of what remains after the trim.
  **`--tools` is variadic, so it must be passed as one argv element.** `--tools A,B` followed by a
  positional swallows the positional; revmux sends the prompt on stdin, so nothing is exposed today,
  and the `=` form is what keeps it that way. `--setting-sources` takes a single value and needs none:
  the empty string is its own argv element, which 2.1.162 accepts.
  **The floor this sets is claude 2.1.162.** Below it, `Grep` and `Glob` named in `--tools` are silently
  ignored on native builds, so a reviewer runs without them and nothing reports it. An unrecognised flag
  is the loud case instead — exit 1 before any model call, which degrades through the normal path.
- **The empty `--setting-sources` also decides what the child stops inheriting, and that is the part
  someone debugging a reviewer needs.** The user and project layers carry `model`, `effortLevel`, `env`,
  `sandbox`, `permissions`, `hooks` and `enabledPlugins`, and none of them reach the agent — a project's
  permission denials and Bash sandbox settings included. A setting an operator needs goes in a `claude`
  wrapper first on `PATH` that runs the real binary with `--settings <file>`, with absolute paths for the
  binary, the file and any helper it names, all outside the checkout under review: the wrapper runs with
  that checkout as its working directory, and an explicit `--settings` file loads whatever it names.
  A roster entry with a bare `claude` runner therefore gets no model or effort from the skipped layers,
  only from managed settings, a wrapper or the environment. Every shipped profile names both
  explicitly, so shipped reviews are unaffected, and `manifest.json` records requested against actual
  either way.
  **`env` is the exception, and which way it falls depends on how revmux was launched.** The flag drops
  the user layer's `env` *block*, but a variable already in revmux's own process environment is
  inherited: `proc.childEnv` passes everything through but `CLAUDECODE` and, unless
  `--preserve-anthropic-api-key` is set, `ANTHROPIC_API_KEY`; `--setting-sources` selects settings
  layers rather than the environment. So a model alias remap like
  `ANTHROPIC_DEFAULT_SONNET_MODEL` still reaches the child on the **headless** path, where a Claude Code
  session has already promoted its own settings `env` into the environment revmux inherits — measured on
  this machine. On the **overlay** path it does not: `launch-revmux.sh` runs revmux under `/usr/bin/env`
  with an explicit variable list, from a backend whose environment predates the user's shell.
  A maintainer reading an unexpected `actual_model` in `manifest.json` needs that split; the flag alone
  does not explain it.
  **`apiKeyHelper` has no such route** — it is a settings key rather than a variable, so a copy in a
  skipped layer is dropped on both paths. The wrapper above is the route: with the empty selection, a
  helper named in a `--settings` file ran and the stream reported `apiKeySource: apiKeyHelper`, measured
  on 2.1.162 and 2.1.345.
- The allowlist is what removes the edit tools from the agent's context — revmux never modifies source —
  and it removes `Task`, so a reviewer cannot fan out into subagents of its own.
  There is no `--disallowedTools`: naming `Edit,Write` in a denylist beside an allowlist that omits them
  states the same thing twice.
  This is best-effort, not a sandbox; the prompt must state the constraint too, and every shipped
  profile and stage prompt does.
  **Do not add a `--disallowedTools` Bash denylist beside the allowlist.**
  `auto` was measured allowing `echo ... > main.go` and `rm -f main.go` to delete a tracked file, so
  the exposure is real — but a shell can write through a redirect, which is syntax rather than a
  command and cannot be denied by name at all, so a Bash denylist buys a fraction of a guarantee while
  costing real capability. `Bash(sed:*)` was tried and reverted: `sed -n '10,20p'` is an ordinary
  read-only way to print a range, and denying it takes investigation away to stop nothing.
  The read-only guarantee here rests on the prompt and on the agent having no reason to write.
  Anything stronger needs a read-only checkout, which is a different design.
- `--disable-slash-commands` prevents a lens agent invoking a skill that spawns its own subagent,
  which would put an agent inside the agent.
  The call site cannot prevent that any other way — it is a property of the invoked skill, not of the caller.
- `--no-session-persistence` avoids leaving one saved transcript per lens per run.
- **`--include-partial-messages` is armour for the idle watchdog, not something revmux decodes.**
  Without it the `StructuredOutput` tool call reaches stdout as a single line written only once it is
  complete, so a large answer means minutes with no byte on either pipe while the agent is working —
  measured killing synthesis twice at exactly 120.2s as it merged 39 findings, then failing the run.
  With it the tool input arrives as `content_block_delta`/`input_json_delta` chunks throughout, which
  is the one liveness signal that window has: the narration contract cannot reach inside a tool call
  the model is still composing, so no prompt wording closes this.
  The decoder needs no case for the new `stream_event` type and must not grow one — the touch is on
  raw bytes in `teeReader.Read`, and `parseStream`'s switch ignoring an unknown type is what keeps the
  deltas out of the log. The cost is archive size, and it is not small: measured at 80-84% growth per
  agent tee, where the deltas are 44-46% of the file. Most of it is `thinking_delta`, which carries
  plaintext reaching the tee through this flag alone — the assistant blocks arrive with `thinking` empty
  and only a `signature` — and the rest is every byte of text and tool input carried a second time
  under roughly 130 bytes of JSON wrapper per chunk.
- The prompt goes in on **stdin**, never as an argv positional.
  Windows `cmd.exe` caps a command line at 8191 characters and a composed lens prompt blows past that instantly.

### Child environment

- **Always strip `CLAUDECODE` from the child environment.**
  revmux is often launched from inside an AI coding session, so the variable is inherited
  and the child refuses to start as a nested session.
  There is no case where passing it through is correct.
- Strip `ANTHROPIC_API_KEY` by default so the child uses the interactive subscription auth rather than per-token billing.
  Expose a `--preserve-anthropic-api-key` escape hatch for users who authenticate by API key.
- **Set `FORCE_PROMPT_CACHING_5M=1` for `claude`, through `runSpec.env`, unless the user already chose a
  TTL.** A subscription defaults to 1-hour prompt cache, and a 1-hour write costs 2x base input against
  1.25x for 5 minutes. A review agent re-reads its prefix seconds apart and exits within minutes, so the
  hour is paid for and never used: 1-hour writes were measured at 59% of reviewer input-side cost, and
  the 5-minute setting cut three Opus reviewers' list cost by 28% in one round.
  Measured on claude 2.1.340 with `--setting-sources project`: `CLAUDE_CODE_PROMPT_CACHE_TTL=5m`,
  `FORCE_PROMPT_CACHING_5M=1` and `--settings '{"promptCacheTtl":"5m"}'` each turn every write into
  `ephemeral_5m_input_tokens`. `FORCE_PROMPT_CACHING_5M=1` beats `CLAUDE_CODE_PROMPT_CACHE_TTL=1h`,
  and `--settings '{"promptCacheTtl":"1h"}'`, which is why `promptCacheEnv` stays away whenever any of
  `FORCE_PROMPT_CACHING_5M`, `CLAUDE_CODE_PROMPT_CACHE_TTL`, `CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL`,
  `ENABLE_PROMPT_CACHING_1H` or `ENABLE_PROMPT_CACHING_1H_BEDROCK` is set. The force variable is used
  rather than the TTL one because it predates it. It overrides the `promptCacheTtl` and
  `subagentPromptCacheTtl` settings keys from every source still loaded (managed settings, a wrapper's
  `--settings`); revmux reads no repository, so the opt-out is one of those variables in
  revmux's own environment. `launch-revmux.sh` forwards all five, or an overlay launch would lose a
  TTL chosen in the calling shell and get 5 minutes where the same setup headless keeps it.
- Never pass `--bare`. It forces API-key auth and skips project-instruction discovery,
  which changes billing and strips the project context every lens agent depends on.

### Idle timeout and hard timeout

Two independent timers catching two different failures.

- **Idle timeout** is the one that matters: derive a cancellable context, arm `time.AfterFunc(idleTimeout, cancel)`,
  and reset it on **every output line** through a touch closure passed into the stream parser.
  When the derived context is canceled but the parent context is alive, that is an idle timeout, not an error —
  set `Result.IdleTimedOut` so the caller can retry rather than fail the run.
- **Every source of life touches it — stdout, stderr and the rollout.** None of the three is noise.
  Codex writes stdout only when it answers, and a modern one streams no reasoning on stderr either: on
  a long review both pipes are silent for minutes while only its rollout file moves. A watchdog missing
  any of the three kills a healthy codex run at the idle timeout, retries it into the same wall, and
  degrades the source that was working. Observed for stdout-only, then observed again for pipes-only.
  The touches are serialized against each other: stdout is read on the calling goroutine, stderr in its
  own, and the rollout tail in a third, so a `Timer` implementation is not required to tolerate
  concurrent callers.
  The hard timeout is what bounds a process that chatters forever without answering.
  Claude has two sources rather than three, and its blind window is its answer rather than its
  reasoning: see `--include-partial-messages` above, which is what fills it.
- **Hard timeout** is a plain `context.WithTimeout` over the whole call,
  catching the slow-but-alive case where the agent keeps emitting output forever.
- Both default to disabled at the executor level; the composition root sets them from config when it builds
  each executor. Not the pipeline — it never constructs one, it receives an injected factory.
- **Draining stderr outlives the line reader that consumes it.**
  A read fault or a line past `maxLineBytes` ends `bufio.Scanner` for good, and returning from the drain
  goroutine there leaves the pipe unread — which fills, blocks the child mid-write, and hangs the stdout
  parse until a timeout kills a run that was working.
  The remainder is copied to `io.Discard` instead: liveness is gone with the scanner, so the run rides on
  the stdout tick and the two timeouts, but the child keeps moving.
  A canceled run skips it — the process group is already being torn down and the pipe closes with it.
- **Both timers come from an injected clock, never from `time.AfterFunc` directly.**
  `.claude/rules/testing.md` forbids wall-clock waits in tests, and an idle-timeout test that actually sleeps
  is either slow or flaky. A recorded fixture that simply ends is EOF, not a stall — proving the watchdog
  fires needs a fake runner that emits fixture bytes and then blocks until cancellation, plus a clock the
  test advances itself.

### Display width belongs to the renderers

The decoder emits text; how much of it fits is decided where the terminal width is known. `textLimit`
is a sanity bound against a pathological block, not a column count.

**Both renderers clip, and that is what makes this safe.** `app/ui` clips through lipgloss against the
width bubbletea reports; `app/revmux/progress.go` has no such width reported to it, so it measures the terminal
itself — `COLUMNS` first, then `term.GetSize` on its own writer, then a fallback for a redirected
stderr. Without that half, moving the cut out of the decoder just replaces a bad truncation with an
unbounded line on stderr.

Cutting in the decoder destroys what no renderer can recover: a Bash command lost its tail at a
constant 60 columns however wide the terminal was, and an assistant block cut at its first line lost
everything after a lead-in — a closing summary reduced to "Summary of what I checked and found:".
A multi-line block is therefore **flattened**, not truncated, since an event is one line by
construction. The one deliberate exception is `rolloutTitle`, which keeps only the first line because
some codex versions append a whole paragraph after the bold title.

**Thinking is not progress and is never emitted.** The blocks arrive with `thinking` empty and only a
`signature`, so a bare "thinking" line reported nothing at all while taking a line of the log. It
existed as a heartbeat for a stream with no other sign of life; the narration contract is what fills
that role now.

### Exit codes are not log lines

`exit 0` is emitted nowhere. The pipeline emits its own done event carrying what the agent actually
produced, and a bare "exit 0" beside it is the last thing a reader sees under an agent that just
finished — pure noise in the one position that should carry the outcome.
Only a non-zero exit emits `EventFinished`, where the code is the point.

That makes the event's absence meaningful, so a test asserting anything about reaping order needs a
failing process to have something to order against. The `fail` helper mode exists for that.

### Process groups

- Set `SysProcAttr{Setsid: true}` **before** `cmd.Start()`.
  `Setsid` (not just `Setpgid`) fully detaches the child from the controlling terminal,
  preventing SIGTTIN/SIGTTOU from stopping the child's process group when a descendant touches terminal I/O.
- Kill the whole **process group** (`-pid`), SIGTERM first, then SIGKILL after a short grace delay.
  Killing only the direct child leaves node subagents and MCP servers orphaned, and they accumulate across a run.
- Kill on normal exit too, not only on cancellation — that is what reaps the orphans.
- Return early on `ESRCH` from SIGTERM so a normal exit does not pay the grace sleep on every call.
- Guard both the wait and the kill with `sync.Once`; the wait must be safe to call repeatedly.

### Shared base, thin executors

`Claude`, `Codex`, `Agy` and `Opencode` all need the same run loop, idle watchdog, process-group teardown and line reader.
Duplicating that gives near-identical `Run` bodies, which `dupl` will fail in lint.

Put the shared machinery on an unexported `proc` struct that all four embed.
Each executor supplies only its own `args()` and its own output parsing.
Model and effort belong on the **per-run request**, not on construction-time options —
a single executor instance has to serve roster entries with different models.

### Raw output belongs to the caller, not just the parser

`Request` carries an optional `RawOutput io.Writer`, and `proc` tees every byte to it **before** parsing.

Without this the archive cannot do its job. Raw stdout is consumed inside `proc` and the per-executor
parsers, so a caller holding only parsed events can never reconstruct byte-identical claude stream-json or
codex prose. Re-serializing parsed events is not the same artifact: a reflection agent reading a paraphrase
of what the model emitted is worse off than one with no data, because it cannot tell the difference.

Tee before parse, not after — a stream that fails to parse is exactly the one worth having on disk.

### Codex differences

Codex is a peer executor, not a special case in the pipeline — but the executor itself is genuinely different.

- **Codex has no `stream-json` equivalent, and its stdout stays empty until it answers.**
  A review agent spends minutes reading and reasoning with not one byte on stdout, so anything watching
  that stream alone shows a banner and then nothing for the whole review.
  Reasoning and tool progress are read from its session rollout file, whose path derives from a session id
  printed in the stderr header banner. `app/executor/rollout.go` tails it: the tail takes only the id
  from stderr, the file is found by globbing `~/.codex/sessions/*/*/*/rollout-*-<id>.jsonl`, and the tail
  outlives the process so the last reasoning step and the answer are not lost.
  Never build a progress event from stderr — that is what the rollout exists to spare.
  The one activity fact read there is the bare `exec` marker behind `Result.SandboxRefused`, below.
- **The glob repeats on every pass; a single look at the banner is a race, and it loses.**
  Codex prints `session id:` *before* it creates the rollout — measured at 32ms between the two — so the
  tail is asked for a file that is not there yet. Returning at that first miss made a codex source silent
  for an entire eleven-minute review while its rollout filled beside it with 28 reasoning records and 12
  tool calls, and one silent source is indistinguishable from a codex that never worked.
  The tail therefore keeps looking until the run's context ends. Nothing is lost by finding the file a
  poll interval late: the read starts at offset zero, so the records written before it was found are
  still reported.
  A test for this must assert the tail has **not** returned before the file is created. Asserting only
  that the records eventually arrive races the test's own write against the tail's first glob, and a
  single-glob tail passes whenever the write wins — which is most of the time. That test was written
  that way first and let the reverted code through.
- **Take reasoning and messages from `response_item` only.**
  Codex writes an `event_msg` record for the same step as well, so handling both reports every step twice.
  Of the assistant's messages only `phase: commentary` is shown: `final_answer` is the JSON that stdout delivers.
  Only the first line of a summary is used: some versions append a whole paragraph after
  the bold title, and forwarding it reintroduces the flood the rollout is read to avoid.
- **A shell tool call whose command cannot be recovered is dropped, not reported by name.**
  `exec`, `exec_command` and `shell` say on their own only that codex called a tool.
  `arguments` carries `cmd`, or `cmdPattern` matches each one out of a `custom_tool_call`'s snippet, one event per command.
  The pattern takes a string only when it is the whole value, because `cmd: "git diff " + sha` is not the command that runs.
  Most snippets of a current codex have no such string, since they go through a helper codex stored earlier in the session.
  Every other tool keeps the name fallback: `apply_patch` and `update_plan` name what the agent is doing.
  Dropping is safe because liveness never rode on these events: the tail touches the idle timer whenever the file advances, never from the sink.
- **`event_msg`/`item_completed` with a `CommandExecution` item carries the command as it ran.**
  Codex 0.180 writes one for every shell command, and a version that writes none still shows what its calls spell out.
  It comes when the command ends, so a command read from its call is reported at once and `rolloutLog.started` keeps its completion from being reported again.
  That compares the text, which is why `rolloutCmds` decodes the snippet's escapes.
  The counts are cleared at the call's output, or a command the call never ran would hide a later one with the same text.
  A command that runs longer than `exec_command` waits, about 10 seconds, completes after that output, so one its call spelled out is reported twice.
  `aggregated_output` is never read: the event stream is archived, and a command's output is not progress.
- **Codex has no `--json-schema`.**
  The executor appends its own "return only JSON matching this shape" contract to the composed prompt,
  rendering `Request.Schema` inline. That field is set for **every** executor and carries the running
  stage's schema, so a codex entry running synthesis or verify asks for that stage's shape.
  Hardcoding a finder-shaped contract here breaks the moment a profile resolves a stage onto codex.
  The wrapper text lives in the executor, never in a lens file, which must stay executor-agnostic.
- The idle watchdog ticks on raw stdout writes rather than parsed events, **on stderr lines, and on
  rollout records**. All three, and the third is not optional.
  A modern codex streams no reasoning on stderr at all: during a long review both pipes are silent for
  minutes while the rollout fills with the steps it is working through. A watchdog reading only the
  pipes kills a healthy run at the idle timeout, retries it into the same wall and degrades the source
  that was working — observed doing exactly that, with both tees zero bytes and the rollout showing
  the agent reasoning two minutes before it was killed.
  `proc` cannot see the rollout, so `runSpec.shareTouch` hands the touch out and the tail calls it
  **whenever the file advances** — never from the sink.
  Touching from the sink ties liveness to the display filter: a `function_call_output`, a `token_count`
  or a reasoning record with an empty summary all move the file without producing an event, so codex
  could be demonstrably working and still starve the timer.
  The touch reaches the tail through an atomic, because the tail starts before `proc.run` exists to
  hand it over; the goroutine blocks on the session id first, so it is always stored before anything
  is read.
  **`Codex.Run` withdraws it before canceling the tail, and that order is the fix — not a comment on
  the final pass.** `run` stops the idle timer on its way out while the tail is still looping, so the
  pass at the top of that loop can otherwise re-arm a timer belonging to a finished run. Suppressing
  the touch only on the tail's own last pass leaves that window wide open.
  **A test must pin both directions of the advance guard.** Asserting only that the timer *is* reset
  passes a tail that touches on every poll — and a watchdog fed by its own polling never fires at all,
  which is invisible from outside. An empty rollout gives the negative case with no timing at all.
  A test for this must isolate the rollout as the only possible source of a reset — empty stdout and a
  single stderr line — or the pipes' own touches drown the signal and it passes with the wiring removed.
- **An empty codex answer can mean its sandbox refused every command, and stdout never says so.**
  A codex launched inside another macOS sandbox cannot apply its own: each command exits 71 with
  `sandbox-exec: sandbox_apply: Operation not permitted`, the agent answers `{"findings":[]}`, and the
  process exits 0.
  `Result.SandboxRefused` takes two facts: codex started no command, and the rollout holds that refusal in
  a tool's output.
  The first comes from stderr, where codex prints an `exec` line above each command as it starts and
  nothing for one its sandbox refuses.
  It has to come from there, because the rollout carries only what the agent's own snippet chose to print:
  across the captured refused runs that was a result object, a wrapped one, the bare text and a whole
  batch as one array, beside tool lists and an empty array.
  Judging those outputs by shape caught two refused runs out of five.
  Both facts are needed, because the user's exec-policy allow rules run a command outside the sandbox, so
  one agent can have some commands refused and others succeed.
  Linux is not covered: no refused Linux run has been captured, so its signature is unknown.
- Extraction must tolerate JSON wrapped in surrounding prose; finding no JSON is a degraded source, not a crash.
- Codex stderr is noisy — startup banner, exec echo, hook lifecycle lines, reasoning stream.
  Forward at most the resolved `model:` / `sandbox:` / `reasoning effort:` header lines, once per process, and suppress the rest.
  **Those go out as `EventInfo`, never `EventActivity`**: the banner prints before codex has contacted a
  model, and `EventActivity` is what releases the pipeline's stagger gate. See `.claude/rules/pipeline.md`.
  Once per process is a `seen` map keyed on the header name, not a position check:
  codex reprints the banner in some runs, and the guard is what makes "once" true.
  **stderr drains in its own goroutine alongside the stdout parse**, so where a forwarded header lands
  relative to the stdout events is unspecified — assert that a repeated header is forwarded once, never that
  it arrives at a particular index. A test doing the latter is flaky by construction and was.
- The resolved `model:` header is also where codex's actual model comes from, since there is no `result`
  event to read it off.
- **The `tokens used` footer on stderr is the run's token count, for the same reason** — there is no usage
  object anywhere else, and leaving it unread reports every codex source as having spent nothing.
  The marker and the number are separate lines, so the marker arms the read and a non-numeric line disarms it:
  codex echoes the whole prompt to stderr, and a lens body carrying those two words must not become a total.
  **Disarming alone is not enough, because an echoed prompt can carry the marker and a number on consecutive lines**,
  and a run that then fails never prints the real footer to overwrite it — so the failed attempt would be charged
  for whatever number the prompt happened to contain.
  The footer is the last thing codex prints, so the count is only reported when nothing followed it once stderr
  has drained. The last footer still wins; a count with content after it is treated as echo and dropped.
- Plan-quota errors arrive on **stderr with an empty stdout**, so a stdout-only error check misses them entirely.
  Only lines prefixed `error:` are read as diagnostics — that prefix gate is what keeps a reasoning stream
  discussing a rate limit from being mistaken for one.
  **The last such line wins, not the first**, for the same reason the token footer does:
  the echoed prompt precedes everything codex reports itself, so a first-match diagnostic names a line the
  prompt quoted — a lens body, a finding describing an error — as the failure,
  and hands `classify` a line that can carry a limit pattern the run never hit.
- `--sandbox` comes from the `codex-sandbox` knob and defaults to `read-only`; revmux itself never asks an
  agent to write. `danger-full-access` exists for a container that is the isolation boundary: codex's
  bubblewrap sandbox needs user namespaces, and without them every command fails before it runs while the
  agent still returns schema-valid empty findings.
- **`-c approval_policy=never` always travels with `--sandbox`.** `codex exec` honors the approval policy in
  `~/.codex/config.toml` whenever `approvals_reviewer` resolves to `auto_review` (already in 0.145), and
  for every config since 0.174 ([openai/codex#63515](https://github.com/openai/codex/pull/63515)), so
  `on-request` with a model reviewer can approve an escalation that runs outside the sandbox and writes
  into the tree under review. With `never` an escalation request fails instead.
  It does not cover a command matching an explicit allow rule in the user's codex exec policy
  (`~/.codex/rules/*.rules`, which "don't ask again" approvals write): that still runs unsandboxed.
- Always start `codex exec` with `--skip-git-repo-check`: exec otherwise refuses to start outside a Git
  repository, and revmux has no VCS dependency.
  The check ignores project trust, as verified in Codex 0.146.0's
  [`exec-lib.rs` (`codex-rs/exec/src/lib.rs`)](https://github.com/openai/codex/blob/rust-v0.146.0/codex-rs/exec/src/lib.rs#L790-L799).

### agy differences

Measured against agy 1.5.16. agy is a peer executor on the shared `proc`, like the others.

- **The prompt goes in on stdin as one stream-json message**, `{"event":"user","message":{"role":"user","content":...}}`.
  `--print` takes the prompt as its value, so a plain stdin prompt is never read, and `--print=-` is taken
  literally as the prompt `-`.
  `--input-format stream-json` with an empty `--print=` reads the message instead, and stdin closing after it
  ends the run after one turn.
- The stream is `init`, `step_update` and one `result` carrying `structured_output`, `status`, `error` and
  `usage`.
  There is no per-model usage map, so the actual model is what `init.model` reports.
  `Result.Tokens` is input plus output plus cache reads; agy's own `total_tokens` leaves the cache reads out.
  `output_tokens` already includes `thinking_tokens` (measured 28,098 against 27,207 on a run whose visible
  output was a few tool calls), so adding `thinking_tokens` counts reasoning twice.
- **A `structured_output` of `null` is normalized to no answer.**
  It decodes as the four bytes `null`, which passes every `len() == 0` no-answer check downstream.
- **Response text arrives as fragments across several updates of one `step_index`**, so it is held until the
  step is done and emitted as one line.
- **The last step streams the answer as text, usually right after a closing line of narration in the same
  step.** Under a schema the trailing JSON is cut off before the line is emitted, since it is already on the
  `result` event; the cut starts at the first `{` whose remainder is valid JSON, because the prose before it
  may mention braces of its own.
- Tool parameters are PascalCase (`Path`, `CommandLine`), which `toolArg` folds.
  A tool step in state `ERROR`, a denial included, goes out as `EventInfo` for the reason claude's
  `permission_denials` do, carrying `tool_info.error.message` when agy reports one: without it a read of
  a file that does not exist was taken for a permission failure in a live trial.
- **Under a schema agy is silent like claude, so it gets the same `NarrationContract`.**
  Measured on one review without it: no step but the last carried any text. With it, every step did.
- **The settings overlay is `{"permissions":{"allow":["read_file(*)"],"deny":["write_file(*)"]}}`.**
  A headless run starts in Auto mode, which wrote a file when asked to.
  `write_file` is the permission kind every file-writing tool is checked under, `edit_file` included, and a
  subagent inherits the rule.
  `--mode plan` blocks writes but fails `run_command` as well, which takes away the `git diff` the design
  depends on, and it returned a null answer.
  A redirect through `run_command` still writes, with or without `--sandbox`, which grants the working
  directory read and write: the same exposure as claude's Bash, for the same reasons.
- **`read_file(*)` is there because a headless run puts shell commands in agy's terminal sandbox**, which
  hides every path it does not mount.
  A `~/.gitconfig` including a file outside those mounts makes every git command fail with exit 128 —
  measured as `fatal: unable to access '~/.gitconfig-local': Operation not permitted` on a plain
  `git diff HEAD` — and a reviewer whose diff fails reviews something other than the change.
  The grant mounts the whole host read-only, which also covers a worktree whose `.git` points outside the
  working directory. Writes are unchanged: the working directory and `/tmp` were writable with and
  without it. The cost is that a reviewer can read what the sandbox hides by default, `~/.ssh`
  included, which is what claude's Read and Bash can already reach.
- **An agy model string names the model family and puts the effort after the colon: `agy/gemini-4-neon:high`.**
  `agy models` lists only effort-suffixed variants such as `gemini-4-neon-high`, but agy also takes the
  bare family with `--effort`, and then `init.model` reports the bare name.
  A suffixed variant beside a different effort is refused before any model call:
  `--model gemini-3.8-flash-low --effort high` exits 1 with a `result` of status `ERROR` and
  `--model gemini-3.8-flash-low conflicts with --effort=high`, which reaches the log as an info line.
  `Runner.or` carries the profile's effort onto an entry of another binary, which the codex peer relies
  on, so a suffixed agy entry under a profile with an effort fails every attempt and degrades.
  An inherited effort the family does not offer fails the same way: `gemini-3.8-flash` has no `xhigh`.
- **Tool-name deny rules such as `invoke_subagent(*)` are accepted and silently ignored**, so nothing stops an
  agy reviewer starting subagents.
  Their writes are denied, but their tool calls never reach the stream; only the `invoke_subagent` step does.
  The permission kinds the binary knows are `command`, `read_file`, `write_file`, `url`, `mcp` and
  `unsandboxed`. Do not add a rule outside them: it looks like protection and does nothing.
- **A thinking step writes nothing to either pipe until it is done, and on a high-effort model it outlasts
  the default `--idle-timeout`.**
  Measured at 83s on `gemini-3.8-flash-medium` and 125s on `gemini-4-neon-high`, where a second step was
  killed at 2m and retried.
  revmux does not tail anything for agy, so the composition root hands the agy executor a 5m idle timeout
  (`options.quietOpts`) whenever `idle-timeout` came from the built-in default; claude and codex keep 2m, so a
  hang in either is still caught there. An explicit flag or config value wins for every executor.
  `Agy.Run` emits the value it runs under as `EventInfo`, which keeps it out of the stagger gate and puts
  it in `events.jsonl`, since `revmux config` reports the knob and not the per-executor result.
  agy's conversation store, `~/.gemini/antigravity-cli/conversations/<conversation_id>.db-wal`, grew every
  3-4s through 45s of silent thinking, so it is the liveness source a tail would read if this changes.
  **Prompt wording does not close the window at an acceptable price.** A profile body asking for one
  question per step halved the longest silence on an adversarial review (129s to 65s) and cost 38% more
  wall time and tokens, since every extra step resends the whole conversation; it would charge claude and
  codex the same overhead without their having the blind window.
- There is no typed rate-limit signal and no agy rate limit has been captured, so no pattern is matched:
  a failed run reports `result.error` as `EventInfo` and degrades through the no-answer path.
- There is no session-persistence flag, so every run is a saved agy conversation.

### opencode differences

Measured against opencode 2.4.3 on `openrouter/deepseek/deepseek-v4-flash`. **v2 only**: 1.x has no
`--standalone` and takes its effort as `--variant`, so supporting both would be two executors behind one
name, and `preflight.sh` refuses a 1.x it finds on `PATH`. opencode is a peer executor on the shared
`proc`, and it is the one that fronts many providers, so its model string is opencode's own
`provider/model` after the first slash: `opencode/openrouter/deepseek/deepseek-v4-flash`.

- **`opencode run` reads the prompt from stdin when stdin is not a TTY**, so the prompt never reaches argv.
- **Always `--standalone`, because it is what carries the per-run environment.** In 2.4.3 `run` never
  starts the background service, but without the flag it hands the prompt to one that is already up —
  and `opencode models` starts one, which then outlives the call — and that service never sees this run's
  permissions or project switches. With the flag nothing was left running, and SIGTERM/SIGKILL of the
  process group left no processes. Model discovery is
  `OPENCODE_CONFIG_PROJECT_DISABLE=1 OPENCODE_DISABLE_PROJECT_CONFIG=1 opencode models --standalone`,
  run from the trusted launch directory and never inside a PR checkout: `models` loads the project config
  of the directory it runs in like `run` does.
- **Both project switches are always `1`, and this is the security boundary.** opencode reads
  `OPENCODE_CONFIG_PROJECT_DISABLE` first and falls back to `OPENCODE_DISABLE_PROJECT_CONFIG`, so an
  inherited `0` in the first would turn the project config back on; the appended values win, since exec
  keeps the last of a duplicated key. Without them a repository's `opencode.json`,
  `.opencode/opencode.json` and `.opencode/` load: their local MCP servers start and their plugins
  (`.opencode/plugin`, `.opencode/plugins`) run, on a prompt that only asked for JSON — code from the
  change under review executing on the reviewer's machine — and an agent rule there is applied after the
  inline rules. With them, `opencode debug config --standalone` lists only the user's global config and
  the inline one, and a hostile repo's marker-writing MCP server and plugin wrote nothing. The price is
  that a root `AGENTS.md` is not loaded; one in a subdirectory still is, once a file beside it is read.
- **An inherited relative `OPENCODE_CONFIG` or `OPENCODE_CONFIG_DIR` is anchored to the directory revmux
  started in.** Both load with the project config off, and left relative they resolve in the child's
  working directory, which under `--workdir` is the reviewed checkout. A value that cannot be anchored is
  cleared. The launcher anchors them the same way before the overlay shell changes directory.
- **The user's global config still loads** — `~/.config/opencode`, its MCP servers and its plugins, which
  start and run. That is not the trust claude extends: claude drops the user's MCP servers through
  `--strict-mcp-config`, and here an MCP tool would be callable without a prompt, directly or through the
  `execute` tool. The tool set is therefore closed, below; the plugins still load and run, and nothing
  revmux passes stops that.
- **Permissions travel in `OPENCODE_CONFIG_CONTENT`**, the inline config, since no flag sets them; that is
  what `runSpec.env` exists for. **The set is closed**: `"*": "deny"` first, since the last matching rule
  wins, then `read`, `grep`, `glob`, `shell`, `webfetch`, `websearch` and `external_directory`. `read`
  keeps opencode's own `.env` rules — `*.env` and `*.env.*` ask, `*.env.example` allow — and a headless
  run turns that ask into a refusal. Under it the model listed exactly `glob`, `grep`, `read`, `shell`,
  `webfetch` and `websearch` as its tools: no edit, write or patch, no `execute`, `question`, `skill`,
  subagent or MCP tool. Asked to write a file it reaches for a shell redirect instead, the same exposure as
  claude's Bash. `external_directory` is what a worktree review reading a task directory outside it needs.
- **The same rules are repeated on `agent.build`**, and `--agent build` pins `run` to it, since a
  `default_agent` in the user's global config would otherwise pick an agent the copy does not reach.
  An agent-level rule in the user's *global* config is applied after the top-level ones — `opencode debug
  agents` reads `edit=deny, edit=allow` — and with only the top-level rules a global
  `agent.build.permission.edit: allow` let the write tool create a file. With the agent-level copy the
  closing rules come last. The flip side: a user's own `shell`, `webfetch` or `external_directory` deny
  does not hold for a reviewer either, since the inline rules win.
- **A headless run auto-rejects anything left at `ask`** (stderr says `permission requested: shell (ls);
  auto-rejecting`) and the `tool_use` part comes back with `status: error`. It does not hang, but the
  reviewer narrows silently, so an errored `tool_use` goes out as `EventInfo` with its error text. `bash`
  is accepted as an alias of `shell`.
- **`share` is pinned to `disabled`** (`manual | auto | disabled` in v2) so a user whose own config shares
  automatically does not upload a review. That the inline value wins over a global `auto` follows from
  the source order `debug config` reports; it was not exercised, since doing so risks an upload.
- **`--archived`** keeps each run's session out of the user's session list. Every run is still a saved
  session; there is no flag to turn that off.
- **The effort is the model's variant, `provider/model#high`**; there is no `--variant` in v2. Variants are
  per model and checked before any request: deepseek-v4-flash accepts `high` and `xhigh` and refuses
  `low`, `medium` and `max` with an `error` event, `Variant unavailable for <model>: low`, and exit 1;
  a model with no variants refuses every one. A roster entry inherits the profile's effort, as agy's
  does, so an opencode entry under a profile whose effort its model lacks fails every attempt and
  degrades — drop the effort from the profile's `model:` and put it on the agents and stages that need
  it. Two cases take no effort, and each is reported as `EventInfo` rather than dropped silently: a bare
  `opencode`, written or inherited, has no model to ride on, and a model that names its own variant
  (`deepseek-v4-flash#none`) keeps it, since a second `#` fails the run. That guard is in
  `Opencode.args`, where the string is built, so `Runner.or` still inherits the effort as before. Whether the variant changes the request is
  not visible in the debug log; reasoning tokens on one prompt ran 157/0 with none, 184/178 at `#high`
  and 221/209 at `#xhigh`, which is suggestive and no more.
- `--format json` writes one event per line: `step_start`, `reasoning`, `text`, `tool_use`, `step_finish`,
  `retry`, `background_wait` and `error`. **A part arrives once it is complete, never as deltas.** Tools
  are `read` (`path`), `shell` (`command`, `workdir`), `grep` and `glob` (`pattern`), which `toolArg`
  already covers.
- **`retry` is a provider backoff opencode scheduled**:
  `{"type":"retry","timestamp","messageID","attempt","nextRetryAt","error":{…}}`, the shape read from the
  2.4.3 JSON writer rather than a capture. It goes out as `EventInfo` with the attempt, the wait and the
  error, since nothing else is written while it waits and the run would otherwise look stalled.
  `background_wait` (`jobs: [{id, kind, title}]`) is not decoded.
- **There is no `--json-schema`.** The executor appends `CodexOutputContract`, and the answer is picked out
  of the final step's text by opencode's own rules; codex keeps its `extract`.
  A **candidate** is a top-level object carrying the first key the stage's schema requires (`findings`
  for find and synthesis, `verdicts` for verify) — the key the pipeline's own `answered` checks, so a
  synthesis answer that omits its empty `open_questions` is not refused here when the stage would take
  it — and a `{}` in narration or an `{"edit":"deny"}` snippet is never one.
  Candidates are compacted, so one answer written twice, once fenced and pretty-printed, is one candidate
  rather than two.
  Candidates accumulate across the step's text parts, so a later part holding none keeps them.
  At the finish the one standing on its own lines — fenced, or alone on
  them — wins over ones inside a sentence, so a `{"findings":[]}` sample quoted after the real answer
  cannot pass the review off as empty; failing any such, the only candidate there is. **Two candidates
  that differ and cannot be told apart are no answer**, since guessing could report a sample as the
  review. A JSON prefix that runs to the end of its part unclosed makes the step unanswered.
- **Only a step finishing with `stop` answers.** `tool-calls` means another step follows; `step_start`,
  `tool_use` and `error` drop what the step held, so narration mid-step cannot make a stall, a crash or a
  truncation look answered and skip the retry. **`length` is the subtle one**: 2.4.3 continues after it,
  telling the model not to repeat itself and to break up the rest, in a new step (a third `length` in a
  row ends the run). So once a step that held answer text — a candidate, or a cut JSON prefix even though
  it does not decode — finishes with `length`, any later `stop` holds at best the remainder and the run
  reads as unanswered. A `length` that cut only a tool call or narration leaves the next step free to
  answer cleanly. deepseek wraps the answer in a ```` ```json ```` fence and sometimes puts a sentence
  before it in the same part; the sentence is emitted and the fence and the object are not.
  `archivedPrompt` gives opencode the output contract for the same reason it gives codex one.
- **`--thinking` puts `reasoning` parts on the stream, and they are the only narration there is.** The part
  is raw reasoning rather than a summary, a paragraph per step, so only its first line is emitted, the
  same cut codex's `rolloutTitle` makes.
- **v2 sends no token total.** Each `step_finish.tokens` carries `input`, `output`, `reasoning` and
  `cache.read`/`cache.write`, and `Result.Tokens` is the sum of all five over every step. Reading a total
  that is not there reported every agent as having spent nothing.
- **No event names the model.** `ActualModel` stays empty rather than echoing the request back as if it
  were confirmed; the report then shows the requested model alone.
- An API failure is an `error` event, `{"type":"error","error":{"type","message"}}`, with exit 1, and it
  goes out as `EventInfo`. No rate limit has been captured, so no pattern is matched.
- **`ANTHROPIC_API_KEY` is stripped for opencode as for claude**, by the shared `proc.childEnv`, so a
  headless `opencode/anthropic/…` keyed by it needs `opencode auth login` or
  `--preserve-anthropic-api-key`, which hands the key to the claude agents as well.
- opencode is given agy's 5m idle timeout through `options.quietOpts`, with the value emitted as
  `EventInfo`, on the reasoning that a part arrives only once complete. **No silence near 2m has been
  seen**: the longest gap in the recorded rounds was 36s, between a `step_start` and its `reasoning`, in a
  7m adversarial review of 148 events at `#high`.

### Error and limit patterns

claude gets its rate-limit signal from the typed `rate_limit_event`, so string matching is only needed for codex.
agy and opencode have neither, see above.
Where patterns are used, tier them: **retry → limit → error**.

- Retry tier covers transient server hiccups: `API Error: 529`, `502`, `503`, `504`.
  `500` is deliberately excluded — it can be a deterministic failure and belongs in the error tier.
- **Never match patterns against the whole output.**
  A review agent's findings text will literally contain the words "rate limit" and "API Error"
  when it is reviewing code that handles rate limits — including this project's own code.
  Check only the tail, and only when the process exited non-zero.
- Skip pattern checks entirely when the context was canceled — a canceled run's tail is meaningless.

### Cross-platform

- Platform-specific code goes in `foo_unix.go` (`//go:build !windows`) and `foo_windows.go` (`//go:build windows`).
- Methods split across build-tagged files are fine, so platform code does not force standalone helpers.
- Windows has no process groups; the stub kills the direct process only, and that is an accepted limitation.
- Verify with `GOOS=windows GOARCH=amd64 go build ./...` before shipping anything touching this package.

### Capturing real streams for fixtures

To learn what the upstream CLIs actually emit, do not launch `claude` or `codex` from an AI agent's own tool shell —
nested launches are commonly blocked by the host tool's permission layer, and the capture silently fails.
Run the capture in a separate, independent terminal session, redirect stdout and stderr to files, and inspect those.
Recorded captures belong in `app/executor/testdata/` as fixtures; see `.claude/rules/testing.md`.
