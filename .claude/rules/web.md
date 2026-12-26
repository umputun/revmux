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

The folding rules in `run.go` are the TUI's: the same log line per event, the same silence before a tool
call earns a log line, the same findings count.
The columns in `lanes.go` are the page's own: `run.note` puts every tool call under the last thing its agent
said, and a line the executor writes about the process itself, `answering` or `exit -1`, is no tool call.
The event that follows an exit code says what became of the agent.
A new `EventKind` needs a case in `run.apply`, or for one of an agent a case in `agent.track` for the log and
one in `run.note` for the columns, which otherwise never show it.

Inputs are read when the round changes state, not on every request.
The review writes the inherited profile before `events.jsonl`, so the read in the active state finds it.

### What protects it

The page shows text a model wrote about code that may come from a stranger's pull request.
Each of these closes one way in, so none is spare:

- It listens on `127.0.0.1` alone, on a port the system picks.
- Every route sits under a random key. That keeps out other users of the machine and a web page that points
  its own DNS name at loopback, so there is no separate Host check.
- The address carries the key, so it goes to stdout and nowhere else.
- No path comes from a request. A tab is looked up among the loaded documents and a stage among those that
  started; anything else is a 404.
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
Poll addresses are built with `url.Values` and handed to the template whole: `html/template` escapes `hx-get` as
HTML and not as a URL, and shipped agent names contain `+`.
The interval is written in milliseconds, because Go prints a minute as `1m0s` and htmx reads that as a second.

A closed note never changes, so a poll sends the top of each column whole and prepends only the notes closed
since. It also carries how many columns the page has, because a verify group that just started has no closed
note a cursor could show it by, and a column the page lacks is sent whole.
A note keeps its id when it closes, which is how `app.js` opens its command list again after the swap.
An `Agents` page whose address names no stage loads again when the next stage starts, and one that names a
stage stays. `raised` is an alias of `findings` once the report is in, or a reload would end in a 404.

`app.js` holds only what htmx and CSS cannot do: which finding is shown, the copy button, and what a swap would
otherwise lose, each of those a defect seen in a browser.
An answer is dropped while the primary button is down, or the click on a link is lost.
That covers a reload too, which htmx does before it asks about a swap.
`dragend` has to end that state too: WebKit sends neither `pointerup` nor `pointercancel` after a link drag,
and a page that misses the end never updates again.

Check a change here in WebKit as well as Chromium. They differ on exactly these points.

### The look

The page is laid out for a browser and does not copy the TUI.
Prose is in the system font. Fixed width with ligatures off is for commands, paths and code alone.
Blue is running, green is finished, crimson is critical or failed, and amber is major, retrying or rate limited.
A color means one of these or an agent. The one exception is the keyboard focus ring, which is blue.

While the review runs there is one column per agent of one stage, never of all stages: seven columns of a
review with verify groups are unreadable. The header's steps choose the stage.
The top of a column is what the agent does now, in the largest text of the column, because that is what
a reader looks for. Its age shows only after `quietAfter`, as silence and not as a stall, which the watchdog
alone decides.
A failed agent stays counted in the header on every tab, since the findings it did not deliver are missing
from all of them.
Afterwards the findings are a list with a reader beside it, below 1000 px above it. Every finding is in the
page and `app.js` shows one, so the page reads as a plain list without the script.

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
