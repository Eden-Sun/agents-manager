#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
if ! command -v go >/dev/null 2>&1; then
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
fi
cd "$root/godaemon"

dirs=()
cmd_test_files=()
cmd_non_test_files=()
fallback_reason=""

while IFS= read -r f; do
    [ -n "$f" ] || continue
    if [[ "$f" != godaemon/* ]]; then
        parts="$(printf '%s\n' "$f" | bash "$root/scripts/ci-changed-parts.sh")"
        if grep -qx -e go -e full <<<"$parts"; then
            fallback_reason="$f"
            break
        fi
        continue
    fi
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
        *.go) ;;
        *)
            fallback_reason="$rel"
            break
            ;;
    esac
    case "/$rel" in
        */testdata/*)
            fallback_reason="$rel"
            break
            ;;
    esac
    dirs+=("$root/godaemon/$(dirname "$rel")")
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

[ "${#dirs[@]}" -gt 0 ] || exit 0

dirs_json="$(printf '%s\n' "${dirs[@]}" | jq -R . | jq -s -c 'unique')"
graph="$(go list -json ./... | jq -s -c '[.[] | {ip: .ImportPath, dir: .Dir, deps: ((.Imports // []) + (.TestImports // []) + (.XTestImports // []))}]')"

plan="$(jq -r --argjson d "$dirs_json" '
  . as $all
  | ([ $all[] | select(.dir as $x | any($d[]; . == $x)) | .ip ]) as $seed
  | if ($seed | length) == 0 or ([ $d[] | select(. as $x | all($all[]; .dir != $x)) ] | length) > 0
    then "FALLBACK unmapped-go-dir"
    else
      ([ $all[] | select(any(.deps[]; . as $p | any($seed[]; . == $p))) | .ip ]) as $importers
      | ($seed + $importers | unique) as $direct
      | ([ $direct[] | select(endswith("/cmd/agents-managerd-go") | not) ] | sort) as $race
      | (any($direct[]; endswith("/cmd/agents-managerd-go"))) as $has_cmd
      | ($seed[] | "SEED " + .),
        ($race[] | "RACE " + .),
        (if $has_cmd then "HAS_CMD 1" else empty end)
    end
' <<<"$graph")"

if grep -q '^FALLBACK ' <<<"$plan"; then
    printf '%s\n' "$plan" | head -n 1
    exit 0
fi

seed_pkgs=()
has_cmd=0
while IFS= read -r line; do
    case "$line" in
        SEED\ *) seed_pkgs+=("${line#SEED }") ;;
        RACE\ *) printf '%s\n' "$line" ;;
        HAS_CMD\ 1) has_cmd=1 ;;
    esac
done <<<"$plan"

if [ "$has_cmd" = 0 ]; then
    exit 0
fi

cmd_dir="$root/godaemon/cmd/agents-managerd-go"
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
