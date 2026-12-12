---
paths:
  - "app/web/**"
  - "app/archive/reader.go"
  - "app/revmux/webcmd.go"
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

The folding rules in `run.go` are the TUI's: the same status text per event, the same silence before a tool
call earns a log line, the same findings count.
A new `EventKind` needs a case in `run.apply` or `agent.track`.

Inputs are read when the round changes state, not on every request.
The review writes the inherited profile before `events.jsonl`, so the read in the active state finds it.

### What protects it

The page shows text a model wrote about code that may come from a stranger's pull request.
Each of these closes one way in, so none is spare:

- It listens on `127.0.0.1` alone, on a port the system picks.
- Every route sits under a random key. That keeps out other users of the machine and a web page that points
  its own DNS name at loopback, so there is no separate Host check.
- The address carries the key, so it goes to stdout and nowhere else.
- No path comes from a request. A tab is looked up among the loaded documents and an agent among the known
  ones; anything else is a 404.
- An input that resolves outside the round gets a notice, never its content. The TUI does follow such a link.
- `html/template` everywhere, and our own goldmark renderers for raw HTML, links and images, which come out
  as text.
- The content security policy allows no inline script, no inline style without the nonce and no other origin.
  So there are no `style` attributes: palette colors are classes, and a profile's hex color goes into the one
  `<style>` block that carries the nonce.

htmx is vendored as one file, with eval and script tags switched off in the page's config.

### Updates

A page asks every second while the round can change, and after that every minute or every third of `--web-idle`,
whichever is shorter. Those requests are what keeps the server up under an open page.
Every 10 seconds `Server.Run` checks how long ago the last request came, and stops at `--web-idle`, or at ten
minutes while the round is pending.
The count starts no earlier than the viewer's start while pending, the last good read while the review runs, and
the moment the round was first seen final after that.
Poll addresses are built with `url.Values` and handed to the template whole: `html/template` escapes `hx-get` as
HTML and not as a URL, and shipped agent names contain `+`.
The interval is written in milliseconds, because Go prints a minute as `1m0s` and htmx reads that as a second.

`app.js` holds only what htmx and CSS cannot do, and each part answers a defect seen in a browser.
A swap is skipped while the primary button is down, or the click on a row is lost.
`dragend` has to end that state too: WebKit sends neither `pointerup` nor `pointercancel` after a link drag,
and a page that misses the end never updates again.

Check a change here in WebKit as well as Chromium. They differ on exactly these points.

### The look

Dark page, graphite background, all text fixed width with ligatures off, so a logged command reads as it ran.
Amber is running and major, green is finished, crimson is critical.
The fonts are the reader's own, JetBrains Mono, then Menlo, then Monaco; none is shipped.
The agent table's track is a faint bar with marks where the agent did something, on one time axis for all rows.
Marks closer than `markStep` are drawn as one.
Below 900 px the last-activity column goes and the list of titles moves above the findings.
