#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
table="$root/scripts/go-cross-reads.tsv"
mode=closure
if [ "${1:-}" = --direct ]; then mode=direct; fi
cd "$root/godaemon"
base="$(pwd -P)"

all() {
    if [ "$mode" = direct ]; then printf 'FALLBACK %s\n' "$1"; else echo ./...; fi
    exit 0
}

files=()
while IFS= read -r f; do
    [ -n "$f" ] || continue
    if [[ "$f" != godaemon/* ]]; then
        parts="$(printf '%s\n' "$f" | bash "$root/scripts/ci-changed-parts.sh")"
        if grep -qx -e go -e full <<<"$parts"; then all "$f"; fi
        continue
    fi
    files+=("${f#godaemon/}")
done
[ "${#files[@]}" -gt 0 ] || exit 0

[ -f "$table" ] || all no-cross-read-table
if grep -rq --include='*.go' '^//go:linkname' .; then all go-linkname; fi

listing() {
    local cfg
    for cfg in linux: linux:race darwin: windows:; do
        GOOS="${cfg%:*}" go list -tags="${cfg#*:}" -json ./... || return 1
    done
}
graph="$(listing | jq -s -c --arg base "$base" '
  group_by(.ImportPath) | map(
    (.[0].Dir | ltrimstr($base) | ltrimstr("/")) as $dir
    | def paths(s): [ .[] | s | if $dir == "" then . else $dir + "/" + . end ] | unique;
    { ip: .[0].ImportPath,
      dir: $dir,
      imp: ([ .[] | (.Imports // [])[] ] | unique),
      test: ([ .[] | (.TestImports // [])[], (.XTestImports // [])[] ] | unique),
      embed: paths((.EmbedFiles // [])[]),
      tembed: paths((.TestEmbedFiles // [])[], (.XTestEmbedFiles // [])[]) })
')" || all go-list-failed

files_json="$(printf '%s\n' "${files[@]}" | jq -R . | jq -s -c 'unique')"
rows_json="$(jq -R -s -c '[ split("\n")[] | select(length > 0 and (startswith("#") | not)) | split("|") | { path: .[0], reader: .[1], kind: .[2] } ]' "$table")"

plan="$(jq -r --argjson files "$files_json" --argjson rows "$rows_json" --arg mode "$mode" '
  . as $all
  | (reduce $all[] as $p ({}; .["/" + $p.dir] = $p.ip)) as $byDir
  | def pkg($d): $byDir["/" + $d];
    def parent: split("/")[:-1] | join("/");
    def own($f):
      [ $all[] | select(any(.embed[]; . == $f)) | { ip, seed: true } ] as $e
      | [ $all[] | select(any(.tembed[]; . == $f)) | { ip, seed: false } ] as $t
      | ($f | split("/")) as $seg
      | ($seg | index("testdata")) as $td
      | if ($e + $t | length) > 0 then $e + $t
        elif $td != null and $td < ($seg | length) - 1 then [ { ip: pkg($seg[:$td] | join("/")), seed: false } ]
        elif ($f | endswith(".go")) then [ { ip: pkg($f | parent), seed: ($f | endswith("_test.go") | not) } ]
        else [ { ip: null } ]
        end;
    def readers($f):
      [ $rows[] | .path as $r | select($f == $r or ($f | startswith($r + "/")))
        | { ip: pkg(.reader), seed: (.kind != "test") } ];
    [ $files[] as $f | (own($f) + readers($f))[] | . + { other: ($f | (endswith(".go") | not) or (split("/") | index("testdata") != null)) } ] as $hits
  | if any($hits[]; .ip == null) then "ALL"
    else
      ([ $hits[] | select(.seed) | .ip ] | unique) as $S
      | ([ $hits[] | select(.seed | not) | .ip ] | unique) as $T
      | def importing($set; field): [ $all[] | select(any(field[]; . as $i | any($set[]; . == $i))) | .ip ];
      if $mode == "direct"
      then
        (($S + $T | unique)[] | "SEED " + .),
        (($S + $T + importing($S; .imp + .test) | unique)[] | "PKG " + .),
        (([ $hits[] | select(.other) | .ip ] | unique)[] | "VIA " + .)
      else
        ({ seen: $S, frontier: $S }
          | until(.frontier | length == 0;
              (importing(.frontier; .imp) - .seen) as $new
              | { seen: (.seen + $new | unique), frontier: $new })
          | .seen) as $C
        | ($C + importing($C; .test) + $T | unique)[]
      end
    end
' <<<"$graph")"

if [ "$plan" = ALL ]; then all "unmapped file"; fi
if [ -n "$plan" ]; then printf '%s\n' "$plan"; fi
