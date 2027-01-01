# Changelog

## v0.7.0

**New Features**
- add `revmux attach`, which opens the terminal UI on a review another process runs, or on a finished one. Closing it does not touch the review, and the same command catches up again #95 @umputun
- rebuild the `revmux web` page around progress and findings. Each reviewer has a line with what it said last and the command it runs, findings show up as they are raised, and each check shows its results as soon as it ends. The finished page opens with the report, and lists below it what was set aside and why. The tabs are gone, the log runs beside the findings #100 #106 @umputun
- add the `claude-tools` setting to limit the tools claude agents may call. The default list is unchanged. Without `Bash` an agent can't run the scope's `git diff` #97 @belaytzev

**Improvements**
- show the commands a codex agent runs through its session helper, and its messages between them. It used to look idle for minutes while it worked #105 @umputun
- make the skill stop the review-fix loop and ask when the fixes alone keep growing the change 710c30b
- bump github.com/yuin/goldmark from 1.8.7 to 1.8.8 #94 @app/dependabot
- bump github.com/charmbracelet/x/ansi from 0.12.0 to 0.12.2 #93 #102 @app/dependabot
- bump golang.org/x/term from 0.48.0 to 0.49.0 #88 @app/dependabot

**Bug Fixes**
- keep terminal escape codes quoted from a reviewed file off the terminal. They could clear the screen or hide text in the findings, and now show as `�` #96 @umputun
- keep the report of a review whose findings sit in several deep directories. The prompt file name could go over 255 bytes, and the run exited 2 with no report #104 @skatset
- keep an opencode model's own `#variant` when the profile sets an effort. Both were passed, and the run failed #92 @mschedrin
- make the skill's self mode copy a prompt from the config directory in use. With `--config-dir` it could copy the one from the home directory #101 @umputun
- close a wrapped bold or code span at the end of each row in an agent's pane, so the style no longer leaks into the text after it #91 @umputun

## v0.6.0

**New Features**
- add `revmux web`, a local page for one review round. It follows a running review live, and opens a finished one with its findings, log and inputs. Ask the skill for the browser view and it gives you the link, for a new round or an existing one #85 @umputun

**Improvements**
- run the codex agent of the `expert` profile on gpt-6.3-astra c61fa4f
- show every command revmux can read from a batched codex call in the progress output, not only the first #87 @umputun
- request the longest background timeout Claude Code allows when the skill launches a review, so it does not cut a long one short #85 @umputun

**Bug Fixes**
- degrade a codex finder that returns no findings when no command started and its session records the macOS sandbox refusal. It used to count as a clean source although it had read nothing. If every source is degraded, the run exits 2 #87 @umputun
- refuse an unknown word on the command line with exit code 2. A typo such as `revmux stat --task x --run 01` used to start a review #86 @umputun

## v0.5.0

**New Features**
- run claude agents with 5-minute prompt cache by default. Setting a prompt cache TTL variable in revmux's own environment opts out #82 @p4elkin
- show a terminal progress bar while a review runs, in Ghostty 1.2+ and agterm #72 @umputun
- add opencode v2 as a fourth runner, for custom profiles #71 @UlugbekMuslitdinov

**Improvements**
- bump charm.land/glamour/v2 from 2.0.1 to 2.1.0 #73 @app/dependabot
- bump github.com/charmbracelet/bubbles from 1.0.0 to 1.0.1 #74 @app/dependabot
- bump github.com/charmbracelet/lipgloss to 1.1.1 #75 @app/dependabot
- bump github.com/charmbracelet/bubbletea from 1.3.10 to 1.3.11 #76 @app/dependabot
- document the agy skill install command in README 6301a97

**Bug Fixes**
- skip the reviewed checkout's claude settings, so hooks in it no longer run during a review. An `apiKeyHelper` or other settings in that repo's `.claude/settings.json` no longer reach the agents either; supply your own through a `claude` wrapper passing `--settings` with a file outside the checkout #83 @umputun
- run codex with approvals disabled, so a reviewer cannot escalate out of its sandbox through an approval #78 @umputun
- fetch the PR base before computing the merge base #84 @umputun

## v0.4.1

**Improvements**
- show what resolved at launch: prompt layers, runners and stage prompts #65 @umputun
- split the shipped SKILL.md into references, so agy loads the whole skill #69 @umputun
- bump github.com/charmbracelet/x/ansi from 0.11.10 to 0.12.0 #66 @app/dependabot
- send first-time feature proposals to Discussions a2942d8

**Bug Fixes**
- record a canceled run and stop before the next stage #65 @umputun

## v0.4.0

**New Features**
- report tokens per pipeline stage #64 @meandnano
- keep the verifier's reason and the findings it rejected #63 @umputun
- pin committed review scopes to the exact commits #63 @umputun
- review a branch that edits .revmux/ under the base's rules #63 @umputun

**Improvements**
- read pinned files by a path relative to the checkout root #63 @umputun
- drop a false reason in token accounting, elide the README stages sample 8254949

**Bug Fixes**
- cmux overlay cwd, inline read-at-target text #63 @umputun

## v0.3.0

**New Features**
- add `comprehensive-plus` profile with an agy adversarial peer #61 @umputun
- add agy as a third runner #60 @umputun
- add Rex backend #58 @belaytzev

**Improvements**
- bump github.com/charmbracelet/x/ansi from 0.11.9 to 0.11.10 #59 @app/dependabot
- update backend counts and order notes for the rex launcher branch d6e91fa

## v0.2.8

**Improvements**
- run codex agents on gpt-6.2-sol and gpt-6.2-astra 8ca33be
- move main package to app/revmux so go install yields revmux #54 @umputun
- tell the round-prep agent that context is a directory b116a46
- describe agent color as painted by Paint/SGR, not lipgloss a85cbb8
- bump golang.org/x/term from 0.47.0 to 0.48.0 #55 @app/dependabot
- bump golang.org/x/sys from 0.49.0 to 0.50.0 #56 @app/dependabot
- bump github.com/yuin/goldmark from 1.8.6 to 1.8.7 #52 @app/dependabot
- bump golang.org/x/term from 0.46.0 to 0.47.0 #47 @app/dependabot

**Bug Fixes**
- route low-confidence singletons to verify instead of dropping them #49 @umputun

## v0.2.7

**Improvements**
- bump github.com/charmbracelet/x/ansi from 0.11.8 to 0.11.9 #44 @app/dependabot
- bump golang.org/x/sys from 0.48.0 to 0.49.0 #43 @app/dependabot
- note the launcher has no test under bash 3.2 b30ccfb

**Bug Fixes**
- carry explicit revmux roots and warn when a worktree holds the archive #46 @umputun
- preserve agterm overlay exit codes on bash 3.2 #42 @umputun

## v0.2.6

**Improvements**
- run codex agents on gpt-6.1-sol e6fb2ea
- copy one file in self mode instead of revmux init 8dc925c
- note that claude agents skip the user settings file 04d35a0

## v0.2.5

**Improvements**
- default codex agents to gpt-6-sol ff07ca3

## v0.2.4

**Bug Fixes**
- start codex exec with --skip-git-repo-check bf6fc92

## v0.2.3

**Improvements**
- run expert's codex agent on gpt-6-astra #34 @umputun
- bump golang.org/x/term from 0.45.0 to 0.46.0 #32 @dependabot

**Bug Fixes**
- emit postflight_steps in the homebrew cask c907610

## v0.2.2

**Improvements**
- add a codex-sandbox knob, default read-only c61c388
- paint the combined pane's log text in the agent's color #28 @umputun
- package the Codex skill for marketplace install #19 @paskal
- install both skills from the marketplace 63644a1
- assert the plugin version in the Claude marketplace too 5b0d487
- bump codex plugin version to 0.5.1 6ee6bc2
- bump github.com/yuin/goldmark from 1.8.5 to 1.8.6 #26 @dependabot

**Bug Fixes**
- publish the overlay pid before entering the working directory #31 @umputun
- publish overlay pid on the iTerm2 path #30 @stillya

## v0.2.1

**Improvements**
- trim reviewer context, and give the loop an exit for an excluded scope #25 @umputun
- scope the confirming-round rule to gating findings a35fe92
- note that the plugin version is maintainer work bf196ea
- bump github.com/stretchr/testify from 1.11.1 to 1.12.1 #17 @dependabot

**Bug Fixes**
- wait before an agent's retry so it does not hit the same window #23 @umputun
- forward CLAUDE_CONFIG_DIR to the overlay child #24 @umputun
- end the rollout liveness case on the tail's own touch 4b87635
- use strings.Cut where only the first field is read 64b4fe3

## v0.2.0

**New Features**
- resolve a project-level `.revmux/profile.md` under the round's own #12 @umputun
- flag redundant code comments 736053b

**Improvements**
- align go comments with the comment rules, fix the treewriter error path #7 @umputun
- surface the skill install beside the binary install, on the site and in the README 0cb124f
- add build badges, a site nav bar and the TUI screenshot to the README 96010bd
- backlog the immaterial gloss and the lens-override panel body bf92e03
- store vendored files without eol conversion 52052d6
- bump github.com/charmbracelet/x/ansi from 0.11.7 to 0.11.8 #11 @dependabot

**Bug Fixes**
- stop closing the tty out from under bubbletea's resize check 774cd46
- name the entry when an escaping link occupies a directory name fb79350
- name the adversarial agent for its lens, not its binary 72263b5
- build the version timestamp with git instead of BSD date 9f33422
- exit the fake CLI through syscall.Exit e01f8ac

## v0.1.0

First release.

revmux runs a structured multi-agent review by spawning and supervising `claude --print` and `codex exec`
subprocesses, then returns findings on stdout as JSON or markdown. It is normally launched by a coding agent
through the shipped skill rather than typed by hand, and the subject can be a change, a plan, a document or a
filed issue.

**The review**

- Three fixed stages: parallel find across a roster of lens agents, one synthesis call that dedupes on
  `(file, line ±2)` and boosts confidence where distinct sources corroborate, then verification grouped so no
  verifier anchors on a neighbour
- A source is a process, never a lens, so an agent carrying two lenses cannot corroborate itself. revmux
  stamps the attribution itself and no schema exposes it to the model
- Supervision per finder: idle and hard timeouts, one automatic retry, and degrade rather than abort with the
  missing source named in the report

**Configuration**

- Eight shipped profiles and thirteen lenses, resolved per file across `./.revmux/`, `~/.config/revmux/` and
  the defaults built into the binary
- One `model:` string per agent or stage selects binary, model and effort together, so claude and codex mix
  inside one review
- A profile composes any number of agents with any lens sets; adding a file under `prompts/profiles/` or
  `lenses/` is all it takes to have your own

**Output and record**

- JSON on stdout by default, markdown with `--markdown`, and exit codes 0, 1 and 2 that callers script
  against
- Task rounds, with every prior round injected into every composed prompt along with an instruction to judge
  it independently
- A run archive per round: composed prompts, verbatim agent output, per-stage findings, an event log of
  stalls and retries, and a manifest recording prompt provenance and requested against actual model
- Terminal UI with a per-process status table, per-agent scrollback and a findings browser, or timestamped
  stderr lines with `--no-tui`

**Around it**

- Five subcommands, all printing JSON: `config`, `new`, `init`, `stats` and `cleanup`
- The caller ships as an agent skill for Claude Code and Codex CLI, with a launcher that runs the TUI in a
  terminal overlay
- Documentation at [revmux.com](https://revmux.com)
