#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
guards="$root/scripts/ci-go-guards.txt"
all() { printf 'FALLBACK %s\n' "$1"; exit 0; }

if [ "$*" = --add-guards ]; then
    plan="$(cat)"
else
    [ "$#" = 2 ] || all usage
    files="$(git -C "$root" -c core.quotePath=false diff --no-renames --name-only "$1" "$2" 2>/dev/null)" || all diff_failed
    plan="$(printf '%s\n' "$files" | bash "$root/scripts/check-go-quick.sh")" || all plan_failed
    case "$plan" in FALLBACK*) printf '%s\n' "$plan" | head -n 1; exit 0 ;; esac
fi
list="$(cat "$guards" 2>/dev/null)" || all no_guard_list
grep -q '[^[:space:]]' <<<"$list" || all no_guard_list
module="$(sed -n 's/^module[[:space:]]\{1,\}//p' "$root/godaemon/go.mod" 2>/dev/null)"
[ -n "$module" ] || all no_module

race="$(sed -n 's/^RACE //p' <<<"$plan")"
cmd="$(sed -n 's/^CMD_RUN //p' <<<"$plan" | tr '|' '\n')"
while IFS= read -r guard; do
    [ -n "$guard" ] || continue
    [ -e "$root/godaemon/$guard" ] || all "guard_missing ($guard)"
    case "$guard" in
        *.go)
            case "$guard" in
                cmd/agents-managerd-go/*/*) all "guard_kind ($guard)" ;;
                cmd/agents-managerd-go/*_test.go) [ -f "$root/godaemon/$guard" ] || all "guard_kind ($guard)" ;;
                *) all "guard_kind ($guard)" ;;
            esac
            tests="$(sed -nE 's/^func ((Test|Fuzz|Example)[A-Za-z0-9_]*)\(.*/\1/p' "$root/godaemon/$guard" | grep -vx TestMain || true)"
            [ -n "$tests" ] || all "guard_without_tests ($guard)"
            cmd+=$'\n'"$tests"
            ;;
        *)
            [ -d "$root/godaemon/$guard" ] && compgen -G "$root/godaemon/$guard/*.go" >/dev/null || all "guard_kind ($guard)"
            race+=$'\n'"$module/$guard"
            ;;
    esac
done <<<"$list"

printf '%s\n' "$race" | sed '/^$/d; s/^/RACE /' | LC_ALL=C sort -u
if grep -qx CMD_ALL <<<"$plan"; then
    echo CMD_ALL
else
    names="$(printf '%s\n' "$cmd" | sed '/^$/d' | LC_ALL=C sort -u | paste -sd '|' -)"
    if [ -n "$names" ]; then printf 'CMD_RUN %s\n' "$names"; fi
fi
