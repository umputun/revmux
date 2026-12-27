# Self mode

Read this when the user asks for self mode, before running anything.

## Self mode — tune the configuration from the record

Triggered by "revmux self", "self-improve revmux", "tune revmux". **It reviews nothing**: no round is
opened, no agent is spawned, and the code in the working directory is never read. It reads what past
rounds produced and proposes changes to the review configuration itself.

**Your job is to hand him conclusions and one concrete change. Not a dashboard.**

### Step S1: Run the analysis

```bash
"<the absolute path this session resolved for scripts/analyze-corpus.py>"
```

It walks the archive and prints numbered conclusions with the numbers behind each, then the tables they
rest on. Read-only, runs no model, safe during a review. `--tasks-dir` points it elsewhere; `--json`
gives the full measurements if you need to reason past what it printed.

**Do not re-derive any of this by hand.** The script encodes readings that were got wrong the first
time — verification looking inert because reclassification is invisible in stage in/out, `tokens`
meaning different things per executor, per-agent rounds being over-counted. Ad-hoc `jq` over the
archive reproduces those mistakes.

Then, for what a proposal would edit rather than what the review did:

```bash
revmux config > /tmp/revmux-config.json
```

**Propose against that, never against the shipped defaults.** A user with his own `comprehensive.md`
runs a roster this skill has never seen.

### Step S2: Decide where the change would be written

**`./.revmux/` and nowhere else.** Never `~/.config/revmux/`, which is the user's cross-project layer.
Never the embedded tree, which is inside the binary — unless the working directory *is* the revmux
repo, where the lens and profile text ships from `app/prompt/defaults/` and a local override would fork
it from what ships.

**Only the file the change edits goes there, and only once he says apply.** Prompt files resolve one
file at a time, so a file absent from `./.revmux/` keeps following the shipped text as revmux upgrades.
`revmux init` writes every resolved file, which freezes the whole tree at this version to change one
file of it — never run it here.

The path is the file's place in the prompt tree, `lenses/<name>.md` or `prompts/profiles/<name>.md`.
If `./.revmux/<path>` exists, edit it in place. Otherwise copy the text that resolves today — the
user layer's file when it has one, the embedded one when not — and edit the copy:

```bash
f=lenses/adversarial.md   # the file the change edits
u="<paths.config_dir from Step S1's /tmp/revmux-config.json>"   # the user layer; --config-dir moves it
if [ ! -e ".revmux/$f" ]; then
  mkdir -p ".revmux/$(dirname "$f")"
  if [ -e "$u/$f" ]; then
    cp "$u/$f" ".revmux/$f"
  else
    d=$(mktemp -d /tmp/revmux-defaults.XXXXXX) && revmux --dump-defaults "$d" && cp "$d/$f" ".revmux/$f"
  fi
fi
```

`--dump-defaults` skips any file already present, so it goes into a new empty directory every time; a
reused one can hold superseded text. When `.revmux/` is tracked in git, say so if he hesitates:
`git checkout` reverts anything he regrets.

### Step S3: Say what it found, briefly

Lead with the conclusions the script printed, in your own words, **two or three sentences each**. Cut
any the user cannot act on. Do not paste the tables — they are there for you, and he asked what to do,
not what the numbers are.

State the sample size once: "24 rounds over 7 tasks, all on this codebase" is a caveat he can weigh.

**Quote a per-lens number only with the ambiguity beside it**, which the script's own last table shows
and `revmux stats` reports as `ambiguous`: a
finding's lenses are model-supplied, and an agent carrying two lenses often names both. A lens whose
ambiguous share is most of its raised count cannot carry a suggestion on its own — report it and propose
nothing. The script's own per-lens demotion column is already narrowed to findings naming a single lens,
for the same reason.

**If the script says the corpus is too thin, stop there.** That is a real answer. Inventing a
suggestion from four rounds is worse than saying there is nothing yet.

### Step S4: Propose one change

One. The most supported, with:

1. **what to change** — `./.revmux/<path>` as Step S2 describes it, and the edit in concrete terms
2. **the number behind it** — the one the script printed, quoted
3. **how you would know it worked** — the measurement that moves if it did, on the next round

Then ask with the harness's own question tool: apply it, skip it, or stop. Act on the answer, then offer the next one the same
way. Stop when he says stop or the conclusions run out. Never batch edits, never apply one unasked.

**A conclusion is not automatically a change.** Several are worth knowing and not worth acting on —
say so and move on rather than manufacturing an edit to go with each.