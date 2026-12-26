#!/usr/bin/env bash
AM_BUN_SHIM_MARKER=1

name=bun
[ "${0##*/}" != bunx ] || name=bunx

is_real() {
    [ -f "$1" ] && [ -x "$1" ] || return 1
    case "${1%/*}" in */bots/*/bin) return 1 ;; esac
    ! head -n 3 "$1" 2>/dev/null | grep -q AM_BUN_SHIM_MARKER
}

find_real() {
    local d self="${0%/*}" behind="" found=0 list
    local IFS=:
    for d in $PATH; do
        if [ "$found" = 1 ]; then behind="$behind${d:-.}:"; fi
        [ "${d%/}" != "$self" ] || found=1
    done
    if [ "$found" = 1 ]; then
        list="$behind$HOME/.bun/bin"
    else
        case "$self" in
            */bots/*/bin) list="$HOME/.bun/bin:$PATH" ;;
            *) list="$PATH:$HOME/.bun/bin" ;;
        esac
    fi
    for d in $list; do
        is_real "${d:-.}/$1" || continue
        printf '%s\n' "${d:-.}/$1"
        return 0
    done
    return 1
}
real="$(find_real "$name")" || { echo "$name: the real $name is not on PATH" >&2; exit 127; }
[ "${AGM_BUN_CAPPED:-}" != 1 ] || exec "$real" "$@"

script_runs_tests() {
    local dir="$1" body
    while [ -n "$dir" ] && [ ! -f "$dir/package.json" ]; do dir="${dir%/*}"; done
    [ -f "$dir/package.json" ] || return 1
    body="$(AGM_PKG="$dir/package.json" AGM_SCRIPT="$2" "$real" -e 'const s = require(process.env.AGM_PKG).scripts?.[process.env.AGM_SCRIPT]; if (s) console.log(s)' 2>/dev/null </dev/null)" || return 1
    printf '%s\n' "$body" | grep -Eq '(^|[;&|(])[[:space:]]*([A-Za-z_][A-Za-z_0-9]*=[^[:space:]]*[[:space:]]+)*bun[[:space:]]+(--[^[:space:]]+[[:space:]]+)*test([[:space:];&|)]|$)'
}

runs_tests() {
    local dir="$PWD" verb=""
    [ "$name" = bun ] || verb=x
    while [ "$#" -gt 0 ]; do
        case "$1" in
            --cwd) dir="$(cd "${2:-.}" 2>/dev/null && pwd)"; shift ;;
            --cwd=*) dir="$(cd "${1#--cwd=}" 2>/dev/null && pwd)" ;;
            -r | --preload | --require | --import | --env-file | --filter) shift ;;
            -e | --eval | -p | --print) return 1 ;;
            -*) ;;
            *)
                case "$verb:$1" in
                    :test) return 0 ;;
                    :run) verb=run ;;
                    :x) verb=x ;;
                    x:bun) verb="" ;;
                    x:*) return 1 ;;
                    *) script_runs_tests "$dir" "$1"; return ;;
                esac
                ;;
        esac
        [ "$#" -eq 0 ] || shift
    done
    return 1
}
runs_tests "$@" || exec "$real" "$@"

cap_mb="${WEB_TEST_MEM_CAP_MB:-6144}"
case "$cap_mb" in '' | *[!0-9]*) cap_mb=6144 ;; esac
[ "$cap_mb" -gt 0 ] || exec "$real" "$@"

if [ "${AGM_BUN_SCOPED:-}" != 1 ] && command -v systemd-run >/dev/null 2>&1; then
    runtime="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
    scope=(systemd-run --user --scope -q -p "MemoryMax=${cap_mb}M" -p MemorySwapMax=0 -p OOMPolicy=continue)
    if [ -S "$runtime/bus" ] && XDG_RUNTIME_DIR="$runtime" "${scope[@]}" -- true >/dev/null 2>&1; then
        XDG_RUNTIME_DIR="$runtime" AGM_BUN_SCOPED=1 exec "${scope[@]}" -- "${BASH:-bash}" "$0" "$@"
    fi
fi

events=""
if [ "${AGM_BUN_SCOPED:-}" = 1 ]; then
    events="/sys/fs/cgroup$(sed -n 's/^0:://p' /proc/self/cgroup)/memory.events"
    [ -r "$events" ] || events=""
fi

tree_of() {
    awk -v root="$1" '
        { parent[$1] = $2; rss[$1] = $3; state[$1] = $4 }
        END {
            if (!(root in parent) || state[root] ~ /^Z/) exit 1
            keep[root] = 1
            do {
                grew = 0
                for (p in parent) if (!(p in keep) && (parent[p] in keep)) { keep[p] = 1; grew = 1 }
            } while (grew)
            for (p in keep) { sum += rss[p]; pids = pids " " p }
            print sum pids
        }'
}

watch_memory() {
    local root="$1" table tree alive over
    while :; do
        table="$(ps -A -o pid=,ppid=,rss=,stat=)" || { echo "$name: ps failed, the memory cap is not watched" >&2; return; }
        alive=1
        tree="$(printf '%s\n' "$table" | tree_of "$root")" || alive=0
        over=0
        if [ -n "$events" ]; then
            [ "$(awk '$1 == "oom_kill" { print $2 }' "$events" 2>/dev/null)" -gt 0 ] 2>/dev/null && over=1
        elif [ "$alive" = 1 ] && [ "${tree%% *}" -gt $((cap_mb * 1024)) ]; then
            over=1
        fi
        if [ "$over" = 1 ]; then
            echo "bun test used more than $cap_mb MB and was killed; a failing assert on a DOM node is the usual cause (WEB_TEST_MEM_CAP_MB)" >&2
            [ -z "${AGM_BUN_CAP_MARK:-}" ] || echo "$cap_mb" >"$AGM_BUN_CAP_MARK"
            [ "$alive" = 0 ] || kill -KILL ${tree#* } 2>/dev/null
            return
        fi
        [ "$alive" = 1 ] || return 0
        sleep 0.5
    done
}
(watch_memory "$$" </dev/null >/dev/null &)

unset AGM_BUN_SCOPED
export AGM_BUN_CAPPED=1
exec "$real" "$@"
