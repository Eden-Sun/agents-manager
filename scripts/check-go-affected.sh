#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root/godaemon"
dirs=()
while IFS= read -r f; do
    [ -n "$f" ] || continue
    if [[ "$f" != godaemon/* ]]; then
        parts="$(printf '%s\n' "$f" | bash "$root/scripts/ci-changed-parts.sh")"
        if grep -qx -e go -e full <<<"$parts"; then
            echo ./...
            exit 0
        fi
        continue
    fi
    rel="${f#godaemon/}"
    case "$rel" in
        *.go) ;;
        *) echo ./...; exit 0 ;;
    esac
    case "/$rel" in
        */testdata/*) echo ./...; exit 0 ;;
    esac
    dirs+=("$root/godaemon/$(dirname "$rel")")
done
[ "${#dirs[@]}" -gt 0 ] || exit 0

dirs_json="$(printf '%s\n' "${dirs[@]}" | jq -R . | jq -s -c 'unique')"
graph="$(go list -json ./... | jq -s -c '[.[] | {ip: .ImportPath, dir: .Dir, deps: ((.Imports // []) + (.TestImports // []) + (.XTestImports // []))}]')"
jq -r --argjson d "$dirs_json" '
  . as $all
  | ([ $all[] | select(.dir as $x | any($d[]; . == $x)) | .ip ]) as $seed
  | if ($seed | length) == 0 or ([ $d[] | select(. as $x | all($all[]; .dir != $x)) ] | length) > 0
    then "./..."
    else
      { seen: $seed, frontier: $seed }
      | until(.frontier | length == 0;
          .frontier as $f
          | ([ $all[] | select(any(.deps[]; . as $p | any($f[]; . == $p))) | .ip ] - .seen) as $new
          | { seen: (.seen + $new | unique), frontier: $new })
      | .seen | sort | .[]
    end
' <<<"$graph"
