#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
if ! command -v go >/dev/null 2>&1; then
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
fi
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

if ! command -v go >/dev/null 2>&1; then
    echo "check-go-affected: 找不到 go（PATH、~/.local/go/bin、~/go/bin），全部都跑" >&2
    all no-go
fi
[ -f "$table" ] || all no-cross-read-table
if grep -rq --include='*.go' '^//go:linkname' .; then all go-linkname; fi

source_list="$(find . \( -name testdata -o -name '_*' -o -name '.?*' \) -prune -o -name '*.go' -print | sed 's#^\./##; s#[^/]*$##; s#/$##' | LC_ALL=C sort -u)" || all source-walk-failed
arch="$(go env GOARCH 2>/dev/null)" || arch=""

left_out() {
    local file="$1" os="$2" race="$3" name last prev expr tag value out=""
    name="${file##*/}"
    name="${name%%.*}"
    name="${name%_test}"
    if [[ "$name" == *_* ]]; then
        name="_${name#*_}"
        last="${name##*_}"
        name="${name%_*}"
        prev="${name##*_}"
        case "$last" in
            386 | amd64 | arm | arm64 | loong64 | mips | mipsle | mips64 | mips64le | ppc64 | ppc64le | riscv64 | s390x | wasm)
                if [ -n "$arch" ] && [ "$last" != "$arch" ]; then return 0; fi
                last="$prev"
                ;;
        esac
        case "$last" in
            aix | android | dragonfly | freebsd | illumos | ios | js | netbsd | openbsd | plan9 | solaris | wasip1 | linux | darwin | windows)
                if [ "$last" != "$os" ]; then return 0; fi
                ;;
        esac
    fi
    expr="$(awk '
        /^[[:space:]]*$/ { next }
        /^\/\/go:build[ \t]/ { sub(/^\/\/go:build[ \t]+/, ""); expr = $0; next }
        /^[[:space:]]*\/\// { next }
        /^package[ \t]/ { print expr; header = 1 }
        { exit }
        END { exit !header }
    ' "$file")" || return 1
    [ -n "$expr" ] || return 1
    while [[ "$expr" =~ ^([^A-Za-z0-9_.]*)([A-Za-z0-9_.]+)(.*)$ ]]; do
        out+="${BASH_REMATCH[1]}"
        tag="${BASH_REMATCH[2]}"
        expr="${BASH_REMATCH[3]}"
        case "$tag" in
            cgo | gc | gccgo | go1.* | goexperiment.* | amd64.* | arm64.*) return 1 ;;
            386 | amd64 | arm | arm64 | loong64 | mips | mipsle | mips64 | mips64le | ppc64 | ppc64le | riscv64 | s390x | wasm)
                [ -n "$arch" ] || return 1
                if [ "$tag" = "$arch" ]; then value=1; else value=0; fi
                ;;
            unix) if [ "$os" = windows ]; then value=0; else value=1; fi ;;
            race) if [ "$race" = race ]; then value=1; else value=0; fi ;;
            "$os") value=1 ;;
            *) value=0 ;;
        esac
        out+="$value"
    done
    out+="$expr"
    [[ "$out" =~ ^[01\ \!\&\|\(\)]+$ ]] || return 1
    value="$((out))" || return 1
    [ "$value" = 0 ]
}

listing() {
    local cfg os race out have missing dir f
    for cfg in linux: linux:race darwin: windows:; do
        os="${cfg%:*}"
        race="${cfg#*:}"
        out="$(GOOS="$os" go list -tags="$race" -json ./...)" || return 1
        [ -n "$out" ] || return 1
        have="$(jq -r --arg base "$base" '.Dir | ltrimstr($base) | ltrimstr("/")' <<<"$out" | LC_ALL=C sort -u)" || return 1
        missing="$(LC_ALL=C comm -23 <(printf '%s\n' "$source_list") <(printf '%s\n' "$have"))" || return 1
        while IFS= read -r dir; do
            [ -n "$dir" ] || continue
            for f in "$dir"/*.go; do
                left_out "$f" "$os" "$race" || return 1
            done
        done <<<"$missing"
        printf '%s\n' "$out"
    done
}
graph="$(listing | jq -s -c --arg base "$base" '
  if any(.[]; .Incomplete == true or .Error != null) then error("broken package") else . end
  | group_by(.ImportPath) | map(
    (.[0].Dir | ltrimstr($base) | ltrimstr("/")) as $dir
    | def paths(s): [ .[] | s | if $dir == "" then . else $dir + "/" + . end ] | unique;
    { ip: .[0].ImportPath,
      dir: $dir,
      imp: ([ .[] | (.Imports // [])[] ] | unique),
      test: ([ .[] | (.TestImports // [])[], (.XTestImports // [])[] ] | unique),
      embed: paths((.EmbedFiles // [])[]),
      tembed: paths((.TestEmbedFiles // [])[], (.XTestEmbedFiles // [])[]) })
')" || all go-list-failed

source_dirs="$(jq -R . <<<"$source_list" | jq -s -c .)" || all source-walk-failed
jq -e --argjson d "$source_dirs" '($d | length) > 0 and ($d - [ .[].dir ] | length) == 0' <<<"$graph" >/dev/null || all incomplete-package-graph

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
