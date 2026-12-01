#!/usr/bin/env bash
# preflight.sh - verify revmux and the model CLIs a profile actually needs.
#
# revmux drives `claude`, `codex`, `agy` and `opencode` as subprocesses, so a missing binary is a run that
# starts, launches agents, and degrades every source before failing with exit 2. Checking
# first turns that into one line of output.
#
# which binaries are needed depends on the resolved profile, not on a fixed list: a profile, a
# roster entry or a stage names one in its `model:`, and a user override can change that. The
# authority is `revmux config`, which reports what resolved rather than what ships.
#
# it also depends on the invocation. --lenses replaces the roster with one agent running on the
# profile's own base runner, so that run needs the base plus the stages and none of the roster's
# own binaries — while an ordinary run needs the roster and the stages and not the base, which
# may name a binary nothing else uses. A stage the run turns off with --no-synthesis or --no-verify
# runs nothing, so its binary is not needed either.
#
# usage: preflight.sh [profile] [--lenses] [--no-synthesis] [--no-verify] [--config-dir <dir>]
#   profile         profile to check; defaults to whatever revmux resolves as its default
#   --lenses        check the invocation --lenses produces rather than the profile's own roster
#   --no-synthesis  the run skips synthesis, so its runner is not checked
#   --no-verify     the run skips verification, so its runner is not checked
#   --config-dir    the run's own --config-dir, so the profiles and rosters checked are the ones it loads
#
# output: one `key: value` line per check, then `ok: true|false`
# exit:   0 all good, 1 something missing

set -u

usage() {
    echo "usage: $(basename "$0") [profile] [--lenses] [--no-synthesis] [--no-verify] [--config-dir <dir>]" >&2
    echo "  profile         profile to check; defaults to whatever revmux resolves as its default" >&2
    echo "  --lenses        check the invocation --lenses produces rather than the profile's own roster" >&2
    echo "  --no-synthesis  the run skips synthesis, so its runner is not checked" >&2
    echo "  --no-verify     the run skips verification, so its runner is not checked" >&2
    echo "  --config-dir    the run's own --config-dir, so the profiles and rosters checked are the ones it loads" >&2
}

# strict: an argument that is not understood is a caller mistake, and silently dropping it checks a
# different invocation than the one asked for — `--lenses=bugs` or a misspelled flag would report a
# clean host for a run that then fails to launch its only finder
profile=""
lenses=""
no_synthesis=false
no_verify=false
cfg_args=()
while [ $# -gt 0 ]; do
    arg=$1
    shift
    case "$arg" in
        --lenses)
            lenses=1
            ;;
        --no-synthesis)
            no_synthesis=true
            ;;
        --no-verify)
            no_verify=true
            ;;
        --config-dir)
            if [ -z "${1:-}" ]; then
                echo "--config-dir needs a directory" >&2
                usage
                echo "ok: false"
                exit 1
            fi
            cfg_args=(--config-dir "$1")
            shift
            ;;
        -*)
            echo "unknown option: $arg" >&2
            usage
            echo "ok: false"
            exit 1
            ;;
        *)
            if [ -n "$profile" ]; then
                echo "unexpected argument: $arg" >&2
                usage
                echo "ok: false"
                exit 1
            fi
            profile="$arg"
            ;;
    esac
done

# executorQuery is the jq that names the binaries this invocation needs. The stages count unless the run
# turns them off; the roster counts only when it will actually run, and the profile's base runner only
# when --lenses replaces that roster with one agent on it. Unioning both over-checks and turns a review revmux can
# run into a preflight failure, which is worse than the gap it would close.
# $p, $ns and $nv are jq's own variables, bound by --arg and --argjson, so the single quotes are
# deliberate. The stage names are the ones revmux config reports and the two flags skip.
# shellcheck disable=SC2016
executorQuery() {
    local stages='(.stages[] | select((.name == "synthesis" and $ns) or (.name == "verify" and $nv) | not) | .executor)'
    if [ -n "$lenses" ]; then
        echo "[.profiles[] | select(.name == \$p) | (.runner.executor, $stages)] | unique | .[]"
        return
    fi
    echo "[.profiles[] | select(.name == \$p) | (.roster[].executor, $stages)] | unique | .[]"
}

ok=true

fail() {
    echo "$1"
    ok=false
}

if ! command -v revmux >/dev/null 2>&1; then
    echo "revmux: MISSING"
    echo "install: brew install umputun/apps/revmux (macOS)"
    echo "     or: go install github.com/umputun/revmux/app/revmux@latest"
    echo "     or: git clone https://github.com/umputun/revmux.git && cd revmux && make install"
    echo "ok: false"
    exit 1
fi
echo "revmux: $(command -v revmux) ($(revmux --version 2>/dev/null || echo 'version unknown'))"

# `revmux config` resolves the whole tree: profiles, rosters, stages and the executor
# vocabulary. It runs no pipeline and writes nothing, so it is safe to call for a probe.
cfg=$(revmux config ${cfg_args[@]+"${cfg_args[@]}"} 2>/dev/null) || {
    fail "config: FAILED - revmux could not resolve its configuration"
    if [ ${#cfg_args[@]} -gt 0 ]; then
        echo "hint: run 'revmux config' with the same --config-dir to see the error"
    else
        echo "hint: run 'revmux config' directly to see the error"
    fi
    echo "ok: false"
    exit 1
}

if command -v jq >/dev/null 2>&1; then
    if [ -n "$profile" ]; then
        known=$(printf '%s' "$cfg" | jq -r --arg p "$profile" '[.profiles[].name] | index($p) // "null"')
        if [ "$known" = "null" ]; then
            fail "profile: UNKNOWN '$profile'"
            echo "available: $(printf '%s' "$cfg" | jq -r '[.profiles[].name] | join(", ")')"
            echo "ok: false"
            exit 1
        fi
        echo "profile: $profile"
    else
        # the resolved default profile, not every profile: checking rosters that will not run reports
        # a missing binary the review never needed
        profile=$(printf '%s' "$cfg" | jq -r '(.knobs[] | select(.name == "profile") | .value) // empty')
        if [ -z "$profile" ]; then
            fail "profile: could not resolve the default from revmux config"
            echo "ok: false"
            exit 1
        fi
        echo "profile: $profile (resolved default)"
    fi
    # a stage runs on every review regardless of the roster unless the run turns it off. What joins
    # the stages is the roster, or — under --lenses, which replaces it — the profile's base runner
    executors=$(printf '%s' "$cfg" | jq -r --arg p "$profile" \
        --argjson ns "$no_synthesis" --argjson nv "$no_verify" "$(executorQuery)")
else
    # jq is how the resolved profile is read, and there is no honest answer without it: checking both
    # binaries instead refuses a single-binary profile on a host that can run it, which is a false
    # failure on a mandatory gate. Saying so names the one thing that fixes it.
    fail "jq: MISSING - cannot read which binaries this profile needs"
    echo "ok: false"
    exit 1
fi

# opencode is driven through flags and an environment only v2 has: a 1.x is found on PATH and then
# fails every attempt, so its version is part of whether it is there at all
opencodeMajor() {
    opencode --version 2>/dev/null | sed -n '1s/^[^0-9]*\([0-9][0-9]*\)\..*/\1/p'
}

for exe in $executors; do
    if ! command -v "$exe" >/dev/null 2>&1; then
        fail "$exe: MISSING - required by this invocation"
        continue
    fi
    if [ "$exe" = opencode ]; then
        major=$(opencodeMajor)
        if [ -z "$major" ]; then
            fail "opencode: $(command -v opencode) is of unknown version - revmux needs opencode v2"
            continue
        fi
        if [ "$major" -lt 2 ]; then
            fail "opencode: $(command -v opencode) is version $major - revmux needs opencode v2"
            continue
        fi
    fi
    echo "$exe: $(command -v "$exe")"
done

echo "ok: $ok"
[ "$ok" = true ] || exit 1
