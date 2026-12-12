# revmux web: a page for watching one review round

## Overview

- `revmux web --task <id> --run <name>` serves one review round as a web page: the agent table and log while the review runs, the findings once it finished, and the caller's inputs.
- A headless run (`--no-tui`) has to exit when its report is written, since the caller waits for that exit. Today its only live view is a log file. A server inside the review process would die exactly when the findings arrive, so the viewer is a separate process with its own lifetime.
- It reads the round directory and writes nothing. The review does not know it exists.
- The shipped skill starts it only when the user explicitly asks for the web view. The skill's default stays as it is.

The look is approved by the owner on a mockup drawn from a real round; "Approved look" below describes it.

## Context (from discovery)

- `app/pipeline/pipeline.go` `emit` writes every event to `events.jsonl` first and synchronously, then offers it to a lossy channel with exactly one reader. The file is the complete feed, and the only one the viewer reads.
- `app/revmux/artifacts.go` `archiveRun` writes `report.md`, then `findings.json`, then fills `manifest.json`. A filled marker therefore means `findings.json` is complete; `findings.json` alone does not mean the run finished.
- `app/archive/archive.go` holds the marker lock for a run's lifetime; `tryLock` is unexported and `Cleanup` already probes it. `task.CheckReclaim` refuses a round holding anything beside `input/` and the marker, so once `events.jsonl` exists no later run can claim the round.
- `app/ui/model.go` `apply`/`track` and `app/revmux/progress.go` each fold events into lines. `ui.ProgressInterval`, `ui.DisplayRoots.Items` and `ui.InputDocument` are already shared with `package main`.
- `app/revmux/inputsnapshot.go` loads the inputs with size and count limits. It does not enter linked directories, but it does follow a linked file, wherever it points. `profileFile` offers the inherited profile only when `ProfileSource` is set.
- `run` in `app/revmux/main.go` measures 19 for cyclomatic complexity and the linter stops at 20, so one more subcommand case fails the lint.
- `pipeline.LaunchAgent` carries name, runner and lenses but no color, so `events.jsonl` cannot tell which color a profile gave an agent.
- `github.com/yuin/goldmark` is a direct dependency and vendored with its extensions. There is no web code in the repo.
- One feed only: a page fed both from memory and from disk has to reconcile the two, and they drift apart on reconnect and on reload.

## Development Approach

- **testing approach**: Regular (code first, then tests), in the same task
- complete each task fully before moving to the next
- every task includes new or updated tests for its code, success and error paths
- all tests pass before the next task starts
- update this plan file when scope changes
- existing review behavior, stdout, exit codes and archive rules stay as they are; the one addition to a review is the `color` field in the launch record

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

Project additions:

- a signature dictated by a library interface is exempt from the parameter limit. Here that is goldmark's node render function, which takes four.
- an export whose contract names a caller in a later task passes the export check. The check is repeated for all of them at the end of Task 3.
- every export named in a Design Contract, struct fields included, gets its one or two line godoc.
- `make lint` is the gate, never `golangci-lint` alone, and `make check-plugins` runs whenever a skill tree changes.

## Testing Strategy

- **unit tests**: every task, against real files in `t.TempDir()` and `httptest`. No test starts a model CLI.
- the repo has no browser test suite and this plan adds none. The page is checked in a real WebKit view and in Chromium as part of Task 3.

## Progress Tracking

- mark completed items with `[x]` immediately when done
- add newly discovered tasks with a ➕ prefix
- document blockers with a ⚠️ prefix

## Solution Overview

```
review process                         viewer process
  emit -> events.jsonl  ------------>  archive.Reader -> web.run (folded state) -> HTML
  archiveRun -> findings.json          (read only)        ^ refreshed by every request
             -> manifest.json                               and by a timer, page open or not
```

- `app/archive` gains a read-only `Reader` over one round: the complete event lines appended since the last call, the round's state, and the finished report. The marker lock stays inside this package.
- `app/web` is a new package: it folds events into page state, renders HTML and serves it. It does not know how a round is laid out on disk.
- `app/revmux/webcmd.go` resolves the round, binds the port, prints the URL and runs the server until it expires or is signaled.
- The browser side is htmx polling plus one small script, described under Polling. Tabs and the agent filter are plain links with query parameters, so a reload or a copied link shows the same thing.

### Decisions carried from the draft

The approved design page is the earlier document. Every decision it made:

| Decision in the design | Status | In this plan |
|---|---|---|
| A separate viewer per round, not a flag on the run and not one server for all rounds | kept | Solution Overview |
| htmx v2 vendored as one file, standard library routing, no new Go module | kept | Task 2 |
| The round directory is the only feed; the viewer writes nothing and controls nothing | kept | Technical Details, Feed |
| Polling once a second with HTML fragments, no event stream | kept | Technical Details, Polling |
| Loopback, random port, random key in the path, fixed set of files | kept | Technical Details, URL and protection |
| Raw HTML shown as text, links and images inactive | kept | same; the address is printed as text |
| Stays up for the whole review, stops 30 minutes after the end with no page open | changed: `--web-idle`, 5 minutes by default. The owner found 30 too long and wants to set it | Technical Details, Lifetime |
| Stops after a few minutes when no review starts | kept, number set | 10 minutes |
| A review that died is shown as ended without a report, never inferred from silence | kept | Technical Details, Round state |
| Page moves to the findings at the end unless the reader picked another tab | kept | Technical Details, Polling |
| Agent table with a time track, no model column | kept | Approved look |
| Immaterial, pre-existing and rejected findings are not listed, as in the TUI | kept | Approved look |
| Fixed-width system fonts, ligatures off, no font files | kept | Approved look; stack is JetBrains Mono, Menlo, Monaco, then generic |
| Launch record gains the agent color | kept | Task 1 |
| Shipped skill starts the viewer only when the user asks for the web view | kept | Task 4 |
| The owner's local setup changes after the merge | kept | Post-Completion |

One decision changed, nothing was dropped.

## Technical Details

**Round state**, decided in `Reader.State` in this order:

1. marker filled: `reported`
2. no `events.jsonl`: `pending`, with or without a marker file. The marker is not probed here, because an empty round may still be claimed and a probe could make that claim fail. The run creates `events.jsonl` after it holds the lock, so the file existing, even empty, makes the probe safe.
3. marker locked by another process: `active`
4. lock free: read the marker again, since the run may have finished between steps 1 and 3. Filled is `reported`, otherwise `incomplete`.

The probe opens the marker, tries the lock and closes at once, never across a request. `reported` and `incomplete` are final and remembered, so a finished round is never probed again. Any other failure is returned as an error, never turned into a state. A run killed before it creates `events.jsonl` stays `pending`: without information from the caller the two look the same.

**Feed.** `Reader.Next` reads from its offset to the last newline and leaves a partial line for the next call. The caller asks for the state before the events, so a final state always comes with every event.

**URL and protection.** The page carries model-written text about code that may come from a stranger's pull request.

- listen on `127.0.0.1:0` only; every route sits under `/<key>/`, where the key is `crypto/rand.Text()` (128 bits or more). Anything else is 404. The key stops other local users and a web page that rebinds its DNS name to loopback, so there is no separate Host check.
- GET only, no control over the review, no path taken from a request: an input tab is a name looked up among the loaded documents, an agent filter is looked up among the known agents. An unknown value is 404. The loader names each document, in a new `Name` field of `ui.InputDocument`: `scope`, `goal`, `profile`, and the round-relative path for a context file, so a context file called `goal` keeps its own tab. They hold across a reload: an index would shift when the inherited profile appears, and the profile's own path changes when it comes from the project.
- the viewer shows nothing from outside the round. An input that resolves outside it through a link gets a tab with a notice instead of its content. The TUI keeps following such links as it does today.
- `html/template` for everything. Finding bodies, fixes and markdown inputs go through goldmark with the table, strikethrough and task list extensions and our own renderers for raw HTML (escaped text), links and autolinks (text, then the address as text) and images (alt text, then the address as text). Table alignment uses `extension.TableCellAlignAttribute`: the default writes a `style` attribute, which the policy below blocks.
- headers on every response: `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; style-src-elem 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff`, `Cache-Control: no-store`. Style blocks are allowed because agterm hands a page its theme in one, and a nonce beside `'unsafe-inline'` would shut it out. Inline scripts, `style` attributes and anything from another origin stay blocked.
- htmx runs with `allowEval`, `includeIndicatorStyles` and `allowScriptTags` off and `selfRequestsOnly` on.
- the URL carries the key, so it goes to stdout only, and the skill does not redirect it into a shared temp file.

**Lifetime.** `Server.Run` checks every 10 seconds, with or without a page open: refresh the state under the mutex, then stop if the deadline passed. The check itself never counts as use; only a request under the key does. The deadline counts from the last such request or from the anchor below, whichever is later:

| State | Anchor | Stops after |
|---|---|---|
| `pending` | the viewer's start | 10 minutes |
| `active` | the last check that succeeded, so it never expires while checks succeed | `--web-idle` |
| `reported`, `incomplete` | when a check or a request first saw that state | `--web-idle` |

A refresh fails when `State` or `Next` does. It keeps the last known state and puts its error on the page, so a viewer that lost its round during a review stops `--web-idle` after the last good check or the last request. A failing `Report` is not a failed refresh: the round is `reported`, and the Findings tab shows the error. An open page keeps asking in a final state too, so an open page keeps the server alive. It asks every 60 seconds, or every third of `--web-idle` when that is shorter, since a page that asks less often than the limit would not count as open. The server sees requests, not pages: it stops at the first check after `--web-idle` has passed since the end of the review or the last request, whichever is later. A page the system suspends in the background stops asking and counts as closed. SIGINT and SIGTERM stop it. Expiry and a signal both exit `0`. `--web-idle` is a runtime knob like the other durations: a flag and a config key, `5m` by default, and zero or less is refused with exit `2`. The 10 second check and the 10 minutes are constants.

**Polling.** `GET /<key>/poll?tab=&agent=&after=N&state=S`, every second while `pending` or `active`, then at the slower rate given under Lifetime. The rate is written in whole milliseconds, `every 60000ms`, because Go prints a minute as `1m0s` and htmx reads that as one second. `S` is the state that page was drawn with, so each page notices a change by itself, whatever the timer or another page saw first. With the round's state now being T:

1. S is `pending` and T is not: `HX-Refresh: true`, whichever tab is open. The reload keeps the query, and picks up the color classes and the inherited profile, neither of which existed before.
2. T is final, S is not, and the query names no tab: `HX-Refresh: true`. The page lands on the findings, or on the log when there is no report.
3. otherwise the new log entries after N, with the header and the agent table as out-of-band swaps, and a new poller carrying T and the next N. The tabs are swapped only when S and T differ. A reader who picked a tab stays on it and sees the Findings tab appear.

A page drawn in a final state never reloads. Poll addresses are built in Go with `url.Values` and handed to the template whole, because `html/template` does not URL-escape `hx-get` and the shipped agent names contain `+`.

`app.js` does three things htmx and CSS cannot:

- keep the log at its end while the reader is at its end. CSS alone moves the text under a reader who scrolled up in WebKit.
- drop a poll answer while a pointer button is down (`preventDefault` on `htmx:beforeOnLoad`, which comes before both a reload and a swap), since replacing a link between press and release loses the click. Only the primary button counts, and `pointerup`, `pointercancel`, `dragend` and `contextmenu` all end it: a dragged link sends no `pointerup`, and WebKit sends no `pointercancel` for it either, and a page that missed the end would never update again. The poller stays in place and asks for the same entries again a second later.
- mark the header as disconnected on `htmx:sendError`, so a page whose viewer is gone does not keep saying Reviewing. The next good poll replaces the header and clears it.

Links in the agent table and the tabs have stable ids, so htmx gives keyboard focus back after a swap.

**Folding rules** are those of the TUI: the status-cell text per event kind, a tool call earns a log line only after `ui.ProgressInterval` of silence, a stage process replaces the findings count a roster agent adds to. Once the report is loaded the count is rebuilt from `report.Findings`, because the verify stage and `--min-confidence` change the set without another event. An agent belongs to the roster when the launch record names it, or, in a round with no launch record, when it first appears before synthesis. Color is the launch record's, otherwise `prompt.DerivedSpec`. One rule differs: a running agent's time is measured to now rather than to the newest event, because the track has to show a silent agent getting longer. In a final state it is measured to the newest event.

**Colors under the CSP.** Palette colors are the static classes `c-0` to `c-15`. A profile's `#RRGGBB` color becomes a class in one `<style>` block on the full page, after a match against `^#[0-9a-fA-F]{6}$`. No `style` attributes.

**Approved look.** Inside agterm the page takes its colors from the terminal's theme, light themes included, through the `--agterm-*` variables agterm gives every page. Anywhere else it is a dark page on graphite. Amber for running and for major, green for finished, crimson for critical. All text fixed width with ligatures off, so a logged command reads exactly as it ran.

- header: task and round, profile, elapsed, findings by severity (`so far` until the report is in), state word on the right: Waiting, Reviewing with the stage, Finished, Ended without a report, or Disconnected. A read error is one line under it, and an undecodable `findings.json` says so in the Findings tab
- agent table: agent, state, time, a time track, last activity. The track is a faint bar from the agent's start to its end with marks where it did something, on a time axis shared by all rows, with stage boundaries and names. Marks too close to tell apart are drawn as one. Drawn as SVG 1000 units wide; only the stage names are placed by percentage.
- tabs: Findings (with its count, only once reported), Log, then one per input. A missing optional input has no tab. The profile a round inherited from the project is an input tab too.
- clicking an agent's row shows the log of that agent, with its name in the Log tab and not on each line; All agents, the tab after it, shows all again. The row link names the log tab, so a reader filtering by agent counts as having picked a tab
- findings: worst first, every body, fix, verifier reason and attribution visible; a list of titles on the left jumps to one. Immaterial, pre-existing and rejected entries are not listed
- below 900 px the last-activity column goes and the title list moves above the findings

## What Goes Where

- **Implementation Steps**: everything in this repository
- **Post-Completion**: the owner's own setup in another repository, and the plugin version

## Implementation Steps

### Task 1: Read a round while a review writes it

**Files:**
- Create: `app/archive/reader.go`, `app/archive/reader_test.go`
- Modify: `app/archive/archive.go`, `app/archive/archive_test.go`
- Modify: `app/pipeline/event.go`, `app/pipeline/pipeline.go`, `app/pipeline/pipeline_test.go`

**Design Contract:**

Type:
- `RoundState string` (exported: `app/web` switches on it) with `RoundPending`, `RoundActive`, `RoundReported`, `RoundIncomplete`
- `Reader` (exported: `app/revmux` opens one and hands it to `app/web`)
- `LaunchAgent` (existing) gains the field `Color string`

Methods (full signatures):
- `(r *Reader) Next() ([]byte, error)`
- `(r *Reader) State() (RoundState, error)`
- `(r *Reader) Report() (finding.Report, error)`
- `(r *Reader) Close() error`
- `(r *Reader) ran() (bool, error)`
- `(r *Reader) held() (bool, error)`

Standalone helpers planned:
- `OpenReader(opts task.Round) (*Reader, error)`: constructor
- `openRound(opts task.Round) (root *os.Root, dir string, err error)`: the checked walk from the tasks root, called by the two constructors `New` and `OpenReader`

Exports (who outside the package calls this):
- `OpenReader`, `Reader.Close`: `app/revmux/webcmd.go`
- `RoundState` and its values, `Reader.Next`, `Reader.State`, `Reader.Report`: `app/web`
- `LaunchAgent.Color`: `app/web`, from the decoded launch record

Godoc that has to say more than the name: `Next` holds back a partial last line; `State` is called before `Next`; `RoundPending` also covers a run killed before it created `events.jsonl`.

- [x] move the walk `New` does before it claims the round into `openRound`, with every check, error text and handle closing unchanged
- [x] implement `Reader` per the contract and "Round state" and "Feed" above; a missing task or round is an error, never an empty viewer
- [x] add `Color string` with `json:"color,omitempty"` to `LaunchAgent`, filled from `AgentSpec.Color` in the launch record
- [x] tests for `Next`: absent file, several calls over a growing file, a partial last line completed later
- [x] tests for `State`: every row of the order above, no marker and an empty marker both `pending`, an empty `events.jsonl`, a final state that is not probed again, a pending round whose marker is left untouched, a live `Archive` in the same test holding the lock, and one finishing in a goroutine while `State` is called in a loop, which must never report `incomplete`
- [x] tests for `Report` and `OpenReader` errors: undecodable `findings.json`, unknown task, unknown round, symlinked round
- [x] test that the launch record carries an authored, a palette and a hex color
- [x] `go test -race ./app/archive/... ./app/pipeline/...` and `make lint` pass

### Task 2: The page and its server

**Files:**
- Create: `app/web/server.go`, `app/web/server_test.go`: routes, key, headers, refresh, lifetime
- Create: `app/web/run.go`, `app/web/run_test.go`: events folded into page state
- Create: `app/web/render.go`, `app/web/render_test.go`: markdown and inline text to safe HTML
- Create: `app/web/templates/page.html`, `app/web/templates/poll.html`, `app/web/templates/parts.html`
- Create: `app/web/static/app.css`, `app/web/static/app.js`, `app/web/static/htmx.min.js`, `app/web/static/htmx.LICENSE`
- Create: `app/web/mocks/round.go`, generated by `//go:generate moq -out mocks/round.go -pkg mocks -skip-ensure -fmt goimports . round:RoundMock`
- Modify: `app/pipeline/event.go`, `app/revmux/progress.go` (godoc only)
- Modify: `app/ui/model.go` (the `Name` field of `InputDocument`)
- Modify: `app/archive/reader.go`, `app/archive/reader_test.go` (`RoundState.Final`)

**Design Contract:**

Type:
- `Config` (exported: `app/revmux` fills it) with `Round round`, `Task`, `Run string`, `Roots ui.DisplayRoots`, `Inputs func() ([]ui.InputDocument, error)`, `Idle time.Duration`
- `Server` (exported: `app/revmux` runs it)
- `round` (interface, unexported: assigned by the caller, never named by it): `Next() ([]byte, error)`, `State() (archive.RoundState, error)`, `Report() (finding.Report, error)`
- `run` (unexported): folded state of the round; holds `agents []*agent` and `entries []entry`
- `agent` (unexported): one table row and its activity times
- `entry` (unexported): one log line, plain data
- `board` (unexported): the agent table as the template draws it, plain data: rows, stage boundaries, axis
- `view` (unexported): everything one page or poll template needs, plain data
- `ui.InputDocument` (existing) gains the field `Name string`, set by the loader in `app/revmux` and read by `app/web`
- `mdRenderer` (unexported): the goldmark instance and its node renderers. Not `renderer`, which is the name of the goldmark package it imports

Methods (full signatures):
- `(s *Server) Path() string`
- `(s *Server) Run(ctx context.Context, ln net.Listener) error`
- `(s *Server) routes() http.Handler`
- `(s *Server) secure(next http.Handler) http.Handler`
- `(s *Server) page(w http.ResponseWriter, r *http.Request)`
- `(s *Server) poll(w http.ResponseWriter, r *http.Request)`
- `(s *Server) view(r *http.Request) (view, error)`
- `(s *Server) current(r *http.Request, build func(*http.Request) (view, error)) (view, error)`: refresh and one of the two below under the mutex
- `(s *Server) pageView(r *http.Request) (view, error)`: `view` plus the report or input of the tab, for a full page only
- `(s *Server) next(v *view, picked string)`: the poll address and its rate
- `(s *Server) tabs(current string) []tab`, `findings(v *view) error`, `severities() []severityCount`, `document(v *view) error`, `address(q url.Values) string`: the parts of a view
- `(s *Server) watch(ctx context.Context)`
- `(s *Server) refresh()`: a failure is kept for the page to show and for `expired`, so it returns nothing
- `(s *Server) expired(now time.Time) bool`
- `(r *run) feed(lines []byte)`
- `(r *run) apply(ev pipeline.Event)`
- `(r *run) count(ev pipeline.Event)`
- `(r *run) agent(name string) *agent`
- `(r *run) log(agent string, after int) []entry`
- `(r *run) board(now time.Time) board`
- `(a *agent) track(ev pipeline.Event) string`
- `(a *agent) due(at time.Time) bool`
- `(md *mdRenderer) document(src string) (template.HTML, error)`
- `(md *mdRenderer) inline(text string) template.HTML`
- `(md *mdRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer)`
- `rawHTML`, `htmlBlock`, `link`, `autoLink`, `image` on `*mdRenderer`, each with goldmark's `renderer.NodeRendererFunc` signature

Standalone helpers planned:
- `New(cfg Config) (*Server, error)`: constructor
- `newMDRenderer() *mdRenderer`: constructor

Exports (who outside the package calls this):
- `Config` and its fields, `New`, `Server.Path`, `Server.Run`: `app/revmux/webcmd.go`
- `archive.RoundState.Final() bool`: `app/web`
- `mdRenderer.RegisterFuncs`: goldmark, through its `NodeRenderer` interface

- [x] fold events into `run` per "Folding rules"; a complete line that does not decode becomes a log entry saying so rather than ending the page
- [x] render the approved look from `html/template` files, with the launch block from `ui.DisplayRoots.Items` as the log's first entry
- [x] serve it per "URL and protection", "Polling" and "Lifetime"; one mutex covers refresh and view building, and the round is read nowhere else. `watch` is the timer loop and returns when the deadline passed or the context ended; `Run` serves until it does
- [x] keep `app.js` to the three jobs listed under Polling
- [x] vendor the htmx 2.0.11 release file unmodified with its license
- [x] the godoc on `EventKind` and on `progress.line` names `app/web` as the third place a new kind needs a case
- [x] tests for folding: every event kind, the heartbeat rule, the findings count across stages, a report whose count differs from the last event's, a round without a launch record, a verify group's color equal to `prompt.DerivedSpec`
- [x] tests for rendering: raw HTML block and inline, `javascript:` and `http:` links, an autolink, an image, a table with aligned columns, an unbalanced fence, a code span holding `<script>`; no output carries a `style` attribute
- [x] tests for the server: wrong or missing key is 404 and does not extend the lifetime, non-GET is refused, every header present, a script in an agent name, activity text, finding title and input file is escaped, hostile hex color never reaches the style block
- [x] tests for polling: only entries after N; the agent filter, following the poll address out of a rendered page for an agent named `bugs+impl`; a reload on leaving `pending` with and without a tab; at the end, two pages, one with a tab and one without, where only the second reloads; a second poll in a final state that does not reload; the slower poller in a final state, `every 60000ms` by default and the matching number for a short limit; an unknown agent and an unknown tab
- [x] tests for errors: a round that cannot be read shows the error and keeps its state; an undecodable `findings.json` shows Finished in the header and the error in the Findings tab
- [x] tests for `watch` under `testing/synctest`, which needs neither a clock setting nor a network, all with no request: `pending` to `active` past 10 minutes stays up, a page leaving during `active` and the review ending stops it `Idle` after the end, refresh failing for that long stops it, a request moves the deadline, a wrong key does not. A test for `Run` ending on cancel
- [x] `go test -race ./app/web/...` and `make lint` pass

### Task 3: The `revmux web` command

**Files:**
- Create: `app/revmux/webcmd.go`, `app/revmux/webcmd_test.go`
- Modify: `app/revmux/config.go`, `app/revmux/config_test.go`, `app/revmux/main.go`, `app/revmux/main_test.go`, `app/revmux/defaults/config`
- Modify: `app/revmux/inputsnapshot.go`, `app/revmux/inputsnapshot_test.go`

**Design Contract:**

Type:
- `webCmd` (unexported): records the selection, like the other subcommands
- `webAddress` (unexported): the printed payload, one field `URL string` with `json:"url"`
- `inputSnapshotter` (existing) gains the field `within string`: when set, a file or directory resolving outside it becomes a notice

Methods (full signatures):
- `(c *webCmd) Execute([]string) error`
- `(o runOpts) command() func() error`
- `(o runOpts) serveWeb(ctx context.Context) error`
- `(o options) viewContext() (reviewContext, error)`

Standalone helpers planned:
- `newInputSnapshotter() *inputSnapshotter`: constructor, so the TUI and the viewer share the display limits

Exports: `webCmd.Execute`, called by go-flags

- [x] move the choice of subcommand out of `run` into `command`, which returns the selected one's function, or nil for a review; `run` calls it and turns an error into exit `2`. The order of the cases, the output and the exit codes of the existing ones do not change
- [x] add the subcommand: `Web webCmd` with `command:"web"` and `description:"serve one round as a local web page"`, `showWeb`, the back-pointer in `parseArgs` and the case in `command`
- [x] add the knob to `options`: `WebIdle time.Duration` with `long:"web-idle"`, `ini-name:"web-idle"`, `default:"5m"` and `description:"stop the web viewer this long after the review ended with no page open"`, and its commented line in `defaults/config`. `serveWeb` refuses zero or less
- [x] `viewContext` names this round's own files and nothing outside it, and does not require a scope: it keeps the path of a missing or empty one, so the tab says what is wrong with the file. A `context/` or a profile snapshot that cannot be read costs its own tab and never the page. The inherited profile comes from the round's `prompts/input-profile.md` when that exists, set in both `Profile` and `ProfileSource`, never from the project file, which may have changed since. The comment on `ProfileSource` says so
- [x] the snapshotter checks `within` with `task.CheckContained`; only the viewer sets it, to the round directory. The check runs only once the file is found to exist, or a missing one would read as a link. The notice is the snapshotter's own, saying the link leaves the round, since the error names the tasks root. The godoc of `CheckContained` covers this second use
- [x] the snapshotter fills `Name` on every document; the TUI ignores it
- [x] `serveWeb` opens the reader, binds, writes `{"url": "…"}` through `writeJSON`, then runs the server under a signal-canceled context. A failure before the bind exits `2` with nothing on stdout
- [x] `Inputs` runs `viewContext` and then the existing snapshotter each time the server asks, which is when the round changes state and not on every page or poll, since the review writes the inherited profile after the viewer may have started
- [x] tests: the URL on stdout answers and is the only thing written there, no `--run`, unknown task, unknown round, an inherited profile that appears after the viewer started, also with an empty `input/profile.md` and the Profile tab open across the reload, a missing and an empty scope, a context file named `goal`, `--web-idle` from the flag and from the config file, zero refused, a linked file pointing outside the round shown as a notice by the viewer and still read by the TUI's loader, a canceled context exits `0`
- [x] run it against a finished round and against a live review started for the purpose, look at every tab at full and narrow width in agterm's WebKit overlay and in Chromium, press and hold an agent row across a poll, drag one and then right-click one and see the page keep updating, stop the viewer under an open page, hide a finished page with a short `--web-idle` and see whether it still keeps the viewer up, kill one review midway, and fix what differs from the approved look
- [x] show the running page to the owner before Task 4
- [x] `make test` and `make lint` pass

### Task 4: Skill trees, documentation and acceptance

**Files:**
- Modify: `.claude-plugin/skills/revmux/SKILL.md`, `plugins/codex/skills/revmux/SKILL.md`
- Modify: `references/invocation.md` and `references/output.md` where they list subcommands or the launch record, in both skill trees
- Modify: `README.md`, `site/docs.html`, `site/reference.html`, `site/index.html`
- Create: `.claude/rules/web.md`
- Modify: `CLAUDE.md`, `.claude/rules/config.md`, `.claude/rules/pipeline.md`, `.claude/rules/tui.md`
- Modify: `.revmux/profile.md`, which tells reviewers the project has no server

- [x] skill Step 4 gains a third form, used only when the user asks for the web view or the browser: start `revmux web` with the same task, run and absolute tasks root, and the same `--config-dir` when the session uses one, as its own background job with no redirect, read the URL from that job's output, give the user the link. If no URL comes, report the log path as today and let the review go on. The progress lines and the overlay form stay as they are, and "show me" still means the overlay
- [x] the skill says the link stops working `--web-idle` after the review ended and the page last asked for an update, 5 minutes by default, that the same command reopens a round, and that the viewer ending needs no message to the user
- [x] add the web-view phrases to both skill descriptions; both `SKILL.md` bodies stay under 23500 bytes and `diff -r` of the two `references/` and `scripts/` trees stays empty
- [x] document `--web-idle` where the other knobs are: the flag and config tables in `site/reference.html` (the sentence between them counts the knobs and is already wrong, so it loses the number), the knob table in `site/docs.html`, the knob list in `.claude/rules/config.md`, and the flag table in `references/invocation.md` in both trees
- [x] document the command on the site (its own section and sidebar entry in `docs.html`, the table in `reference.html`, one sentence on the landing page) and in the README's subcommand table
- [x] correct every place that describes the subcommands as printing JSON and exiting, with five still doing so and `web` printing its URL and then serving: the stdout rule in `CLAUDE.md`, `.claude/rules/config.md` (the exit code paragraph, the carve-out paragraph, and the passage on where `task.CheckContained` applies), the README sentence over its table, `site/reference.html` above its table, `site/docs.html` in the introduction and the exit codes, and `references/invocation.md` in both trees (the "take no round" paragraph and the exit code paragraph)
- [x] the statements that a new event kind needs a case in both renderers name the web page as the third: `.claude/rules/pipeline.md`, `.claude/rules/tui.md`
- [x] `.claude/rules/web.md` records: one feed from disk, state before events, when the marker may be probed, the protection list, the approved look, and that the viewer writes nothing
- [x] `CLAUDE.md`: project structure, `web.md` in the rules index, the subcommand bullet's list, and the event-kind bullet, which now names `app/web` as a place a new or renamed kind needs a case
- [x] `.revmux/profile.md` says what the viewer is: loopback only, read only, started by hand
- [x] acceptance: every statement in Overview and Technical Details holds in the built binary; `make test`, `make lint`, `make check-plugins` and `make build` pass; coverage of `app/web` and the new archive code is at least 80%
- [ ] move this plan to `docs/plans/completed/`

## Post-Completion

*No checkboxes: these happen outside this repository or belong to the maintainer.*

- the owner's local setup is updated separately once this is merged
- the plugin version bump and the changelog entry are done at release

Smells pre-check: 11 items fixed (lint limit in `run`, goldmark signatures, missing types and exports, loader contract, timer). Not applied: a shared helper for `resolveContext` and `viewContext`, which have only the name check and the task lookup in common.
