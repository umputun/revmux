---
worth: later
where: .claude-plugin/skills/revmux/references/self.md
added: 2026-11-30
---
# self mode copies a prompt from a fixed config directory

When `./.revmux/<path>` is absent, step S2 seeds it from `$HOME/.config/revmux/<path>` when that file
exists, else from the embedded tree. A session running with `--config-dir <dir>` resolves its user layer
from `<dir>`, so the copy can hold different text from the prompt that resolves in the configuration S1
inspected, and the project override it creates can win on later runs from that checkout that use that
prompt. `revmux config` reports the directory as `paths.config_dir`, and S1 already saves that output.
The same snippet is in `plugins/codex/skills/revmux/references/self.md`.

Found by revmux on the skill-split branch; read from the text, not reproduced. The snippet predates that
branch, which only moved it.
