---
paths:
  - "app/web/**"
  - "app/archive/reader.go"
  - "app/revmux/webcmd.go"
  - "app/revmux/attachcmd.go"
---

## Web page — `revmux web`

One process serves one round.
It is started beside the review and never by it, so a viewer that fails or is stopped costs the review nothing.

**It only reads.**
The viewer writes no file, claims no round and has no control over the review: every route is a GET.
Do not add a button that stops, retries or deletes anything; that turns a page into a control API.

### One feed, from disk

Everything on the page comes from the round directory: `events.jsonl` by byte offset and the report once the
marker is filled, both through `archive.Reader`, and the inputs through `Config.Inputs`.
There is no channel to the pipeline and no second code path for a finished round, which is why the same page
opens a review that is running and one from last month.

Two rules of reading a round another process writes are easy to break:

- **Ask for the state before the events.** The run writes its last event before it fills the marker, so a
  final state read first always comes with every event. The other order can end a page one event short.
- **Probe the marker's lock only once `events.jsonl` exists.** The run creates that file after it takes the
  lock. Before it, a probe could hold the lock at the moment the run claims the round, and the claim would
  fail.

A round killed before it created `events.jsonl` looks the same as one that has not started, so it stays `pending`.
That is why a pending viewer has a limit of its own.

`run.go` folds the events and `view.go` decides what the page says about them.
The log shows every command, where the TUI and the plain renderer show one after a silence: a page scrolls.
A line the executor writes about the process itself, `answering` or `exit -1`, is no command, and its settings are
in the block that opens the log.
A new `EventKind` needs a case in `run.apply`, or for one of an agent a case in `agent.track` for its row and one in
`agent.line` for the log, which otherwise never show it.

**A finding's place comes from the verify events.** A group's `agent_started` names the findings it checks, and its
`agent_done` or `agent_degraded` the same ones with their verdicts.
A group canceled while it waits for its turn has only the degraded event, so that one claims its findings too.
A `dropped` event carries findings as well and claims none.
Only a check that ended decides: a verdict on a raised or merged finding is a model's stray one and is dropped.
A finding given back `unverified` counts as neither checked nor waiting.
Ids are unique within a stage and come back in the next one, so what synthesis reports replaces what was raised.
A round recorded before the groups named their findings shows its checks as rows and its findings without a result.

Inputs are read and rendered when the round changes state, not on every request.
The review writes the inherited profile before `events.jsonl`, so the read in the active state finds it.

### What protects it

The page shows text a model wrote about code that may come from a stranger's pull request.
Each of these closes one way in, so none is spare:

- It listens on `127.0.0.1` alone, on a port the system picks.
- Every route sits under a random key. That keeps out other users of the machine and a web page that points
  its own DNS name at loopback, so there is no separate Host check.
- The address carries the key, so it goes to stdout and nowhere else.
- No path comes from a request. A poll sends a count and two fingerprints, and they only decide what is left out of
  the answer.
- An input that resolves outside the round gets a notice, never its content. `revmux attach` does the same; the
  TUI of a running review does follow such a link.
- `html/template` everywhere, and our own goldmark renderers for raw HTML, links and images, which come out
  as text.
- The content security policy allows no inline script, no `style` attribute and no other origin.
  It does allow `<style>` blocks, because agterm hands a page its theme in one, and a nonce would shut that
  out: a browser that sees a nonce ignores `'unsafe-inline'`.
  So text that got past escaping could restyle the page or hide a finding, but not run or load anything from
  elsewhere, and a profile's hex color is matched against `hexColor` before it reaches the `<style>` block.

htmx is vendored as one file, with eval and script tags switched off in the page's config.

### Updates

A page asks every second while the round can change, and after that every minute or every third of `--web-idle`,
whichever is shorter. Those requests are what keeps the server up under an open page.
Every 10 seconds `Server.Run` checks how long ago the last request came, and stops at `--web-idle`, or at ten
minutes while the round is pending.
The count starts no earlier than the viewer's start while pending, the last good read while the review runs, and
the moment the round was first seen final after that.
Poll addresses are built with `url.Values` and handed to the template whole.
The interval is written in milliseconds, because Go prints a minute as `1m0s` and htmx reads that as a second.

There is one page and one poll. An answer always has the header, and the row of each agent at work.
A poll names what its page has: how many log entries, and a fingerprint of the list and of the documents.
New entries go in on top of the log, and the list or the documents come whole when their fingerprint changed.
**The list's fingerprint leaves out what changes every second**, the `json:"-"` fields of `row`, or the findings
under a reader would be drawn again each time. A new field that changes with the clock goes there too.
The rule for a profile's own color is part of the list, since the colors arrive with the first event.
The documents stay outside the header and the list, or a swap would close the one that is open.

`app.js` holds only what htmx and CSS cannot do: the copy button, and what a swap would otherwise lose, which is the
open findings, the open document and the place read in each part that scrolls.
It keeps an open finding in view where it is, else the first one in view, else a reviewer's row, and leaves a part at
its top alone.
htmx gives the keyboard focus back only to an element with an id, so every `<summary>` has one.
A document's id is its name and not its place in the list: the inherited profile joins the list when the review starts.
Elements are found by `getElementById`: a finding's id has a `+` in it, which a selector reads as its own.
Log lines have a whole number of pixels, because a fraction lost at each poll adds up to a drift.
An answer is dropped while the primary button is down, or the click on a link is lost.
`dragend` has to end that state too: WebKit sends neither `pointerup` nor `pointercancel` after a link drag,
and a page that misses the end never updates again.

Check a change here in WebKit as well as Chromium. They differ on exactly these points.

### The look

The page is laid out for a browser and does not copy the TUI.
Prose is in the system font. Fixed width with ligatures off is for commands, paths and code alone.
Blue is running, green is finished or a finding its check confirmed, crimson is critical or failed, and amber is major, retrying or rate limited.
A color means one of these or an agent. The one exception is the keyboard focus ring, which is blue.

The left part answers two questions, what the review is doing and what it found, in that order while it runs and with
the report first once it is over. The log has the right part to itself, and goes below in a window under 1100 px wide
or 500 px high, where the whole page scrolls. The hub opens the page at about 1285x835, so it has to read well there.

- **Finding**: a row per reviewer with its last words and its command, then what was raised so far.
  That heading says the findings are neither merged nor checked, and the page never merges them itself.
- **Merging**: the reviewers fold into one line, which stays through the rest.
- **Checking**: each finding stands under its check. The headline counts findings and not checks, since
  `--max-parallel` can hold back a check nobody knows of yet.
- **Over**: the report, then what was set aside with the reason when there is one, open questions included.
  Synthesis fills `open_questions` and `pre_existing` without a reason or a check, so the list a finding is in names
  its result, and the heading does not say a check dropped them.

A row's silence shows only after `quietAfter`, as silence and not as a stall, which the watchdog alone decides.
A failed reviewer is named in the header to the end, since the findings it did not deliver are missing.
A round that ended leaves nothing waiting or being checked.
Every finding is a `<details>` and every document a `popover`, so both work without the script.

Colors follow the terminal theme inside agterm, light themes included, and are a dark graphite set anywhere else.
agterm gives every page `--agterm-background`, `--agterm-foreground` and `--agterm-color-0` to `-15`;
`app.css` reads each with the graphite value as its fallback and never sets one.
The quieter text colors, the panels and the rules are mixes of the foreground into the background.
A palette color used for text is mixed toward the foreground, since a light theme's yellow is unreadable as it is.
Palette slots 0, 7, 8 and 15 come from the text color too, since black or white is often the background itself.
A new color comes from these variables, never from a literal, and is looked at on a light theme as well: a
native control drawn by the browser follows `color-scheme` and not the theme, which is why the scrollbar and
the task-list checkboxes are colored here.
The page picks up a changed theme when it is loaded again.
No font is shipped.
