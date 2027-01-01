#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
if ! command -v go >/dev/null 2>&1; then
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
fi
cd "$root/godaemon"

files=()
cmd_test_files=()
cmd_non_test_files=()
fallback_reason=""

while IFS= read -r f; do
    [ -n "$f" ] || continue
    files+=("$f")
    [[ "$f" == godaemon/* ]] || continue
    rel="${f#godaemon/}"
    case "$rel" in
        go.mod | go.sum)
            fallback_reason="$rel"
            break
            ;;
        internal/schemaguard/* | internal/schemaguard)
            fallback_reason="schemaguard (${rel})"
            break
            ;;
        internal/auth/policy* | internal/auth/policy/*)
            fallback_reason="auth/policy (${rel})"
            break
            ;;
        internal/db/* | internal/db)
            fallback_reason="db (${rel})"
            break
            ;;
        internal/ports/* | internal/ports)
            fallback_reason="ports (${rel})"
            break
            ;;
    esac
    case "$rel" in
        cmd/agents-managerd-go/*_test.go)
            cmd_test_files+=("$root/godaemon/$rel")
            ;;
        cmd/agents-managerd-go/*.go)
            cmd_non_test_files+=("$rel")
            ;;
    esac
done

if [ -n "$fallback_reason" ]; then
    printf 'FALLBACK %s\n' "$fallback_reason"
    exit 0
fi

[ "${#files[@]}" -gt 0 ] || exit 0

plan="$(printf '%s\n' "${files[@]}" | bash "$root/scripts/check-go-affected.sh" --direct)"

if grep -q '^FALLBACK ' <<<"$plan"; then
    printf '%s\n' "$plan" | head -n 1
    exit 0
fi

seed_pkgs=()
has_cmd=0
cmd_via=0
while IFS= read -r line; do
    case "$line" in
        SEED\ *) seed_pkgs+=("${line#SEED }") ;;
        PKG\ */cmd/agents-managerd-go) has_cmd=1 ;;
        PKG\ *) printf 'RACE %s\n' "${line#PKG }" ;;
        VIA\ */cmd/agents-managerd-go) cmd_via=1 ;;
    esac
done <<<"$plan"

if [ "$has_cmd" = 0 ]; then
    exit 0
fi

if [ "$cmd_via" = 1 ]; then
    printf 'CMD_ALL\n'
    exit 0
fi

cmd_dir="$root/godaemon/cmd/agents-managerd-go"

test_decls() {
    awk '
        function names(s, n, i, part) {
            if (!match(s, /^[A-Za-z_][A-Za-z0-9_]*([ \t]*,[ \t]*[A-Za-z_][A-Za-z0-9_]*)*/)) return
            n = split(substr(s, 1, RLENGTH), part, /[ \t]*,[ \t]*/)
            for (i = 1; i <= n; i++) print kind, part[i]
        }
        /^(var|const|type) \($/ { kind = $1; block = 1; next }
        block && /^\)/ { block = 0; next }
        block && /^\t[A-Za-z_]/ { names(substr($0, 2)); next }
        /^(var|const|type) / { kind = $1; sub(/^[a-z]+ /, ""); names($0); next }
        /^func \(/ {
            sub(/^func \(/, ""); sub(/\).*/, ""); sub(/\[.*/, ""); n = split($0, part, /[ *]+/)
            print "method", part[n]; next
        }
        /^func / {
            sub(/^func /, ""); sub(/[[(].*/, "")
            if ($0 !~ /^(Test|Fuzz|Example)/ || $0 == "TestMain") print "func", $0
        }
    ' "$1"
}

shares_helpers() {
    local file="$1" decls kind name other others=()
    [ -f "$file" ] || return 0
    decls="$(test_decls "$file")" || return 0
    for other in "$cmd_dir"/*_test.go; do
        [ "$other" = "$file" ] || others+=("$other")
    done
    while read -r kind name; do
        [ -n "$kind" ] || continue
        case "$kind:$name" in
            method:*) grep -qx "type $name" <<<"$decls" || return 0 ;;
            *:_ | func:init | func:TestMain) return 0 ;;
            *) [ "${#others[@]}" -gt 0 ] && grep -qw -- "$name" "${others[@]}" && return 0 ;;
        esac
    done <<<"$decls"
    return 1
}

if [ "${#cmd_test_files[@]}" -gt 0 ]; then
    for tf in "${cmd_test_files[@]}"; do
        if shares_helpers "$tf"; then
            printf 'CMD_ALL\n'
            exit 0
        fi
    done
fi

matched_files=()
add_matched_file() {
    local cand="$1" existing
    [ -f "$cand" ] || return 0
    if [ "${#matched_files[@]}" -gt 0 ]; then
        for existing in "${matched_files[@]}"; do
            [ "$existing" = "$cand" ] && return 0
        done
    fi
    matched_files+=("$cand")
}

if [ "${#cmd_test_files[@]}" -gt 0 ]; then
    for tf in "${cmd_test_files[@]}"; do
        add_matched_file "$tf"
    done
fi

if [ "${#seed_pkgs[@]}" -gt 0 ]; then
    for sp in "${seed_pkgs[@]}"; do
        case "$sp" in
            */cmd/agents-managerd-go) continue ;;
        esac
        while IFS= read -r tf; do
            [ -n "$tf" ] && add_matched_file "$tf"
        done < <(grep -l "\"${sp}\"" "$cmd_dir"/*_test.go 2>/dev/null || true)
        base="${sp##*/}"
        if [ "${#base}" -ge 4 ]; then
            for tf in "$cmd_dir"/"${base}"*_test.go "$cmd_dir"/*_"${base}"*_test.go; do
                [ -f "$tf" ] && add_matched_file "$tf"
            done
        fi
    done
fi

unmatched_cmd_non_test=0
if [ "${#cmd_non_test_files[@]}" -gt 0 ]; then
    for nf in "${cmd_non_test_files[@]}"; do
        case "$nf" in
            cmd/agents-managerd-go/main.go | cmd/agents-managerd-go/wire.go | cmd/agents-managerd-go/api.go | cmd/agents-managerd-go/live.go | cmd/agents-managerd-go/cmds.go | cmd/agents-managerd-go/launch.go | cmd/agents-managerd-go/serve_cmd.go)
                unmatched_cmd_non_test=1
                continue
                ;;
        esac
        stem="${nf#cmd/agents-managerd-go/}"
        stem="${stem%.go}"
        stem="${stem%_windows}"
        stem="${stem%_other}"
        stem="${stem#wire_api_}"
        stem="${stem#wire_runners_}"
        stem="${stem#wire_lifecycle_}"
        stem="${stem#wire_hosts_}"
        stem="${stem#wire_dom_}"
        stem="${stem#wire_}"
        stem="${stem#cmds_}"
        stem="${stem#live_}"
        found_for_nf=0
        if [ "${#stem}" -ge 4 ]; then
            for tf in "$cmd_dir"/"${stem}"*_test.go "$cmd_dir"/*_"${stem}"*_test.go; do
                if [ -f "$tf" ]; then
                    add_matched_file "$tf"
                    found_for_nf=1
                fi
            done
        fi
        if [ "$found_for_nf" = 0 ]; then
            unmatched_cmd_non_test=1
        fi
    done
fi

if [ "$unmatched_cmd_non_test" = 1 ]; then
    printf 'CMD_ALL\n'
    exit 0
fi

if [ "${#matched_files[@]}" -gt 0 ]; then
    cmd_tests="$(grep -hE '^func (Test|Fuzz|Example)[A-Za-z0-9_]*\(' "${matched_files[@]}" 2>/dev/null | sed -E 's/^func ([A-Za-z0-9_]+)\(.*/\1/' | LC_ALL=C sort -u | paste -sd '|' - || true)"
    if [ -n "$cmd_tests" ]; then
        printf 'CMD_RUN %s\n' "$cmd_tests"
        exit 0
    fi
fi

printf 'CMD_RUN TestEveryRegisteredWriteRouteBelongsToExactlyOneGroup|TestLiveSupervisorLateBoundPortsAreAssigned\n'
