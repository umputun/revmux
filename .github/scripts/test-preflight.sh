#!/usr/bin/env bash
# tests for the skill's scripts/preflight.sh, run against a fake revmux and fake model CLIs.
# regression: an explicit --config-dir never reached `revmux config`, so a profile defined only there
# failed as unknown and a roster changed there was checked against the default one.
# regression: a stage turned off by --no-synthesis or --no-verify still required its binary.
set -u

script="${1:-.claude-plugin/skills/revmux/scripts/preflight.sh}"
case "$script" in
    /*) ;;
    *) script="$PWD/$script" ;;
esac
[ -r "$script" ] || { echo "$script: cannot read" >&2; exit 1; }
jq_bin=$(command -v jq) || { echo "jq is required to run these tests" >&2; exit 1; }

work=$(mktemp -d "${TMPDIR:-/tmp}/test-preflight.XXXXXX") || exit 1
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin" "$work/models"
ln -s "$jq_bin" "$work/bin/jq"
cat > "$work/bin/revmux" <<'FAKE'
#!/usr/bin/env bash
if [ "${1:-}" = "--version" ]; then
    echo "revmux fake"
    exit 0
fi
printf '%s\n' "$@" > "$FAKE_ARGV"
[ -z "${FAKE_FAIL:-}" ] || exit 1
dir=""
while [ $# -gt 0 ]; do
    [ "$1" = "--config-dir" ] && dir="$2"
    shift
done
claude='{name: "base", runner: {executor: "claude"}, roster: [{executor: "claude"}], stages: [{executor: "claude"}]}'
local='{name: "local", runner: {executor: "claude"}, roster: [{executor: "codex"}], stages: [{executor: "claude"}]}'
staged='{name: "staged", runner: {executor: "claude"}, roster: [{executor: "claude"}], stages: [{name: "synthesis", executor: "codex"}, {name: "verify", executor: "agy"}]}'
oc='{name: "oc", runner: {executor: "claude"}, roster: [{executor: "opencode"}], stages: [{executor: "claude"}]}'
if [ -n "$dir" ]; then
    jq -n "{knobs: [{name: \"profile\", value: \"local\"}], profiles: [$claude, $local]}"
    exit 0
fi
jq -n "{knobs: [{name: \"profile\", value: \"base\"}], profiles: [$claude, $staged, $oc]}"
FAKE
printf '#!/bin/sh\nexit 0\n' > "$work/models/claude"
printf '#!/bin/sh\nexit 0\n' > "$work/models/codex"
chmod +x "$work/bin/revmux" "$work/models/claude" "$work/models/codex"
mkdir -p "$work/claude-only"
ln -s "$work/models/claude" "$work/claude-only/claude"
# one directory per opencode the version check must tell apart, each beside claude
for v in "opencode v2.4.3" "1.18.23" "garbage"; do
    d="$work/oc-$(printf '%s' "$v" | tr -c 'a-z0-9' '_')"
    mkdir -p "$d"
    ln -s "$work/models/claude" "$d/claude"
    printf '#!/bin/sh\necho "%s"\n' "$v" > "$d/opencode"
    chmod +x "$d/opencode"
done

export FAKE_ARGV="$work/argv"
base_path="$work/bin:/usr/bin:/bin"

failures=0
fail() {
    echo "FAIL: $1" >&2
    failures=$((failures + 1))
}

expect_line() {
    printf '%s\n' "$2" | grep -qxF -- "$3" || fail "$1: no line '$3' in output:
$2"
}

expect_argv() {
    local want got
    want=$(printf '%s\n' "${@:2}")
    got=$(cat "$FAKE_ARGV" 2>/dev/null)
    [ "$got" = "$want" ] || fail "$1: revmux argv
want: $want
got:  $got"
}

run() {
    local models=$1
    shift
    rm -f "$FAKE_ARGV"
    out=$(PATH="$base_path:$models" "$script" "$@" 2>"$work/stderr")
    code=$?
    err=$(cat "$work/stderr")
}

confdir="$work/config dir"
mkdir -p "$confdir"

run "$work/models" local --config-dir "$confdir"
[ "$code" -eq 0 ] || fail "explicit config dir: exit $code, out: $out, stderr: $err"
expect_argv "explicit config dir" config --config-dir "$confdir"
expect_line "explicit config dir" "$out" "profile: local"
expect_line "explicit config dir" "$out" "codex: $work/models/codex"
expect_line "explicit config dir" "$out" "ok: true"

run "$work/models" --config-dir "$confdir"
[ "$code" -eq 0 ] || fail "default from config dir: exit $code, out: $out"
expect_line "default from config dir" "$out" "profile: local (resolved default)"
expect_line "default from config dir" "$out" "ok: true"

run "$work/claude-only" --config-dir "$confdir" local
[ "$code" -eq 1 ] || fail "missing executor under config dir: exit $code, want 1"
expect_line "missing executor under config dir" "$out" "codex: MISSING - required by this invocation"
expect_line "missing executor under config dir" "$out" "ok: false"

run "$work/models" local
[ "$code" -eq 1 ] || fail "no config dir: exit $code, want 1"
expect_argv "no config dir" config
expect_line "no config dir" "$out" "profile: UNKNOWN 'local'"

run "$work/claude-only"
[ "$code" -eq 0 ] || fail "bare default: exit $code, out: $out"
expect_argv "bare default" config
expect_line "bare default" "$out" "profile: base (resolved default)"
expect_line "bare default" "$out" "ok: true"

stage_cases=(
    "|codex agy|"
    "--no-synthesis|agy|codex"
    "--no-verify|codex|agy"
)
for c in "${stage_cases[@]}"; do
    IFS='|' read -r flag missing present <<<"$c"
    # shellcheck disable=SC2086
    run "$work/claude-only" staged $flag
    [ "$code" -eq 1 ] || fail "staged '$flag': exit $code, want 1"
    for exe in $missing; do
        expect_line "staged '$flag'" "$out" "$exe: MISSING - required by this invocation"
    done
    for exe in $present; do
        printf '%s\n' "$out" | grep -q "^$exe:" && fail "staged '$flag': $exe checked for a stage the run skips"
    done
done

run "$work/claude-only" staged --no-synthesis --no-verify
[ "$code" -eq 0 ] || fail "both stages off: exit $code, out: $out, stderr: $err"
expect_line "both stages off" "$out" "ok: true"

# regression: an opencode 1.x on PATH passed, then failed every attempt on flags only v2 has
run "$work/oc-opencode_v2_4_3" oc
[ "$code" -eq 0 ] || fail "opencode v2: exit $code, out: $out"
expect_line "opencode v2" "$out" "opencode: $work/oc-opencode_v2_4_3/opencode"
run "$work/oc-1_18_23" oc
[ "$code" -eq 1 ] || fail "opencode 1.x: exit $code, want 1"
expect_line "opencode 1.x" "$out" "opencode: $work/oc-1_18_23/opencode is version 1 - revmux needs opencode v2"
run "$work/oc-garbage" oc
[ "$code" -eq 1 ] || fail "opencode of unknown version: exit $code, want 1"
expect_line "opencode of unknown version" "$out" "opencode: $work/oc-garbage/opencode is of unknown version - revmux needs opencode v2"

usage_cases=(
    "option without a value|--config-dir"
    "empty config dir|--config-dir||local"
    "unknown option|--config|$confdir"
    "two profiles|local|base"
)
for c in "${usage_cases[@]}"; do
    IFS='|' read -r -a parts <<<"$c"
    name=${parts[0]}
    run "$work/models" "${parts[@]:1}"
    [ "$code" -eq 1 ] || fail "$name: exit $code, want 1"
    [ -n "$err" ] || fail "$name: no error on stderr"
    expect_line "$name" "$out" "ok: false"
    [ ! -e "$FAKE_ARGV" ] || fail "$name: revmux config ran"
done

FAKE_FAIL=1 run "$work/models" --config-dir "$confdir" local
[ "$code" -eq 1 ] || fail "config failure: exit $code, want 1"
expect_line "config failure" "$out" "config: FAILED - revmux could not resolve its configuration"
expect_line "config failure" "$out" "hint: run 'revmux config' with the same --config-dir to see the error"

FAKE_FAIL=1 run "$work/models" local
[ "$code" -eq 1 ] || fail "bare config failure: exit $code, want 1"
expect_line "bare config failure" "$out" "hint: run 'revmux config' directly to see the error"

if [ "$failures" -gt 0 ]; then
    echo "$failures failure(s)" >&2
    exit 1
fi
echo "preflight.sh: all tests passed"
