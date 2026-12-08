#!/usr/bin/env bash
# regression: a SKILL.md body grew past what agy loads and nothing measured it.
set -u

src=$PWD
work=$(mktemp -d "${TMPDIR:-/tmp}/test-validate-codex.XXXXXX") || exit 1
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/.github/scripts"
cp "$src/.github/scripts/validate-codex-marketplace.py" "$work/.github/scripts/"
cp -R "$src/.agents" "$src/.claude-plugin" "$src/plugins" "$src/.opencode" "$work/"

claude_skill=".claude-plugin/skills/revmux/SKILL.md"
codex_skill="plugins/codex/skills/revmux/SKILL.md"
opencode_skill=".opencode/skills/revmux/SKILL.md"
limit=23500

failures=0
fail() {
    echo "FAIL: $1" >&2
    failures=$((failures + 1))
}

run() {
    out=$(python3 "$work/.github/scripts/validate-codex-marketplace.py" 2>&1)
    code=$?
}

write_skill() {
    python3 - "$work/$1" "$2" "$3" "$4" <<'PY'
import sys

path, front, unit, count = sys.argv[1], int(sys.argv[2]), sys.argv[3], int(sys.argv[4])
text = "---\nname: revmux\ndescription: " + "d" * front + "\n---\n" + unit * count
with open(path, "w", encoding="utf-8", newline="") as stream:
    stream.write(text)
PY
}

restore() {
    cp "$src/$1" "$work/$1"
}

expect_pass() {
    run
    [ "$code" -eq 0 ] || fail "$1: exit $code, output: $out"
}

expect_fail() {
    run
    [ "$code" -ne 0 ] || fail "$1: passed"
    case "$out" in
        *"$2"*) ;;
        *) fail "$1: no '$2' in output: $out" ;;
    esac
}

expect_pass "current tree"

for skill in "$claude_skill" "$codex_skill" "$opencode_skill"; do
    write_skill "$skill" 20 x "$limit"
    expect_pass "$skill at the limit"
    write_skill "$skill" 20 x $((limit + 1))
    expect_fail "$skill one byte over" "$skill: body is $((limit + 1)) bytes, limit is $limit"
    restore "$skill"
    expect_pass "$skill restored"

    write_skill "$skill" 30000 x 1000
    expect_pass "$skill large front matter, small body"
    write_skill "$skill" 20 é $((limit / 2 + 1))
    expect_fail "$skill multibyte body over in bytes, under in characters" "$skill: body is"
    restore "$skill"

    printf -- '---\nname: revmux\nno closing line\n' > "$work/$skill"
    expect_fail "$skill unterminated front matter" "$skill: front matter is not terminated"
    printf 'no front matter\n' > "$work/$skill"
    expect_fail "$skill missing front matter" "$skill: front matter is missing"
    restore "$skill"
done
expect_pass "all restored"

if [ "$failures" -gt 0 ]; then
    echo "validate-codex-marketplace.py: $failures failed" >&2
    exit 1
fi
echo "validate-codex-marketplace.py: all tests passed"
