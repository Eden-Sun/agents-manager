#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-p3-shadow-report.sh [--ref <git ref>] [--out-dir <目錄>] [--keep]
  產生 go-p3 影子驗收報告（P3-6c）：reports/go-p3-shadow-report.md 與 .json。
  不帶 --ref：在臨時 worktree 以 origin/main 為基底，合入合流佇列（AM_P3_REPORT_QUEUE，順序照 issue #2517）
    中還沒進 main 的下 AM_P3_REPORT_DEPTH 張（預設 1），再合 AM_P3_REPORT_EXTRA（預設 origin/go/2505 origin/go/2528）。
    3g supervisor 六場景另在 AM_P3_REPORT_SUPERVISOR_REF（預設 origin/go/2506）自己的樹跑（它的基底與 main 的 store 重複宣告，合不進整合樹）。
    衝突只在非 Go 檔（文件、tsv）時以 union 自動解；動到 Go 檔的衝突整條略過並列出衝突檔。
  AM_P3_REPORT_BASE 可把基底釘在某個 commit（預設 origin/main），用來對齊既有壓測 JSON 的受測基底。
  帶 --ref：直接用那個 ref，不合併。
  Go 測試走 AM_P3_REPORT_GO（預設整合樹的 scripts/go-remote.sh go）。
  6a 矩陣要 Rust 測試二進位：AM_P3_MATRIX_LOG 指向 `run-p2-contract.sh -json` 的輸出時採用它，否則標未執行。
  6b：AM_P3_SHADOW_REPORT 指向既有的 JSON 時採用；否則 AM_P3_SHADOW_BUNDLES 存在就在本機回放，都沒有標無錄製。
  --keep 保留臨時 worktree 與中間檔（印出路徑）。
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

parse_go_map() {
    local var=$1 f
    local -a files=()
    shift
    for f in "$@"; do [ -f "$f" ] && files+=("$f"); done
    [ "${#files[@]}" -gt 0 ] || return 0
    awk -v var="$var" '
        $0 ~ "^var " var " = map\\[string\\]string\\{" { on = /\{$/; next }
        on && /^}/ { on = 0 }
        on && match($0, /^[[:space:]]*"[^"]+":[[:space:]]*"/) {
            line = $0
            sub(/^[[:space:]]*"/, "", line)
            key = line; sub(/".*/, "", key)
            val = line; sub(/^[^"]*":[[:space:]]*"/, "", val); sub(/",[[:space:]]*$/, "", val)
            printf "%s\t%s\n", key, val
        }' "${files[@]}"
}

tsv_to_object() {
    jq -Rn '[inputs | split("\t") | select(length >= 2) | {key: .[0], value: (.[1:] | join("\t"))}] | from_entries'
}

unported_counts() {
    local dir=$1
    [ -d "$dir" ] || { echo '[]'; return 0; }
    { grep -rhoE --include='*.go' --exclude='*_test.go' '^func \([a-z]+ \*?[A-Za-z]*Unported[A-Za-z]*\) [A-Z][A-Za-z]*' "$dir" |
        sed -E 's/^func \([a-z]+ \*?([A-Za-z]+)\) .*/method\t\1/' || true
      grep -rhoE --include='*.go' --exclude='*_test.go' '\bErr[A-Za-z]*Unported\b[[:space:]]*=' "$dir" |
        sed -E 's/[[:space:]]*=$//; s/^/sentinel\t/' || true
    } | jq -Rn '[inputs | split("\t") | {kind: .[0], name: .[1]}] | group_by(.kind + .name) | map({kind: .[0].kind, name: .[0].name, count: length})'
}

pending_routes() {
    local dir=$1 tickets
    [ -d "$dir" ] || { echo 'null'; return 0; }
    tickets=$(awk -F'\t' '
        FNR > 1 && NF >= 3 {
            key = $1 " " $2
            if (key in seen) { printf "pending 路由重複：%s（%s、%s）\n", key, seen[key], FILENAME >"/dev/stderr"; bad = 1 }
            seen[key] = FILENAME
            print "\t" $3
        }
        END { exit bad }' "$dir"/*.tsv) || return 1
    jq -Rn '[inputs | select(startswith("\t")) | ltrimstr("\t")] | {total: length, by_ticket: (group_by(.) | map({ticket: .[0], count: length}) | sort_by(-.count))}' <<<"$tickets"
}

conflict_needs_skip() {
    local f
    for f in "$@"; do
        case "$f" in
            *.go | godaemon/go.mod | godaemon/go.sum) return 0 ;;
        esac
    done
    return 1
}

union_resolve() {
    local f base ours theirs
    for f in "$@"; do
        base=$(mktemp) ours=$(mktemp) theirs=$(mktemp)
        git show ":1:$f" >"$base" 2>/dev/null || : >"$base"
        git show ":2:$f" >"$ours" 2>/dev/null || : >"$ours"
        git show ":3:$f" >"$theirs" 2>/dev/null || : >"$theirs"
        git merge-file --union -q "$ours" "$base" "$theirs" || true
        cp "$ours" "$f"
        git add -- "$f"
        rm -f "$base" "$ours" "$theirs"
    done
}

program_tree() {
    local lines
    lines=$(git -C "$1" ls-tree -r HEAD -- godaemon) || return 1
    awk -F'\t' '$2 !~ /_test\.go$/ && $2 !~ /\/testdata\//' <<<"$lines" | sha256sum | cut -c1-64
}

p3_base() { echo "${AM_P3_REPORT_BASE:-origin/main}"; }

in_main() {
    local base tree
    base=$(p3_base)
    git merge-base --is-ancestor "$1" "$base" 2>/dev/null && return 0
    tree=$(git merge-tree --write-tree "$base" "$1" 2>/dev/null) || return 1
    [ "$tree" = "$(git rev-parse "$base^{tree}")" ]
}

ledger_rows() {
    awk -F'|' 'NF >= 5 && $0 ~ /^[[:space:]]*\|/ {
            gap = $2; ticket = $3; owner = $4
            gsub(/^[[:space:]]+|[[:space:]]+$/, "", gap); gsub(/^[[:space:]]+|[[:space:]]+$/, "", ticket); gsub(/^[[:space:]]+|[[:space:]]+$/, "", owner)
            if (gap == "缺口" || gap ~ /^:?-+:?$/ || gap == "") next
            printf "%s\t%s\t%s\n", gap, ticket, owner
        }' |
        jq -Rn '[inputs | split("\t") | {gap: .[0], ticket: .[1], owner: .[2],
            items: (.[0] | gsub("（[^）]*）|\\([^)]*\\)"; "") | [splits("、")] | map(select(test("\\S"))) | length),
            tickets: ([.[1] | scan("#[0-9]+")] | unique)}]'
}

ticket_open() {
    if [ -n "${AM_P3_TICKET_STATES:-}" ]; then
        [ "$(jq -r --arg n "$1" '.[$n] // "OPEN"' <<<"$AM_P3_TICKET_STATES")" != CLOSED ]
        return
    fi
    local st
    st=$(gh issue view "${1#\#}" --json state -q .state) || return 2
    [ "$st" != CLOSED ]
}

unported_ledger() {
    local body source rows
    if [ -n "${AM_P3_UNPORTED_LEDGER:-}" ]; then
        body=$(cat "$AM_P3_UNPORTED_LEDGER") || { echo null; return 0; }
        source="AM_P3_UNPORTED_LEDGER"
    elif body=$(gh issue view 2544 --json body -q .body 2>/dev/null) && [ -n "$body" ]; then
        source="issue #2544"
    else
        echo null
        return 0
    fi
    rows=$(ledger_rows <<<"$body")
    [ "$(jq length <<<"$rows")" -gt 0 ] || { echo null; return 0; }
    local -A state=()
    local t rc
    for t in $(jq -r '.[].tickets[]' <<<"$rows" | sort -u); do
        rc=0
        ticket_open "$t" || rc=$?
        case $rc in
            0) state[$t]=OPEN ;;
            1) state[$t]=CLOSED ;;
            *) echo null; return 0 ;;
        esac
    done
    local states='{}'
    for t in "${!state[@]}"; do states=$(jq -c --arg k "$t" --arg v "${state[$t]}" '.[$k] = $v' <<<"$states"); done
    jq -c --arg source "$source" --argjson st "$states" \
        '{source: $source, rows: map(. + {open: ((.tickets | length) == 0 or any(.tickets[]; $st[.] != "CLOSED"))})}' <<<"$rows"
}

DEFAULT_QUEUE="2517:W0 2526:W8 2518:W1A 2519:W1B 2530:W1E 2535:W9 2523:W4 2520:W1C 2529:W1D 2525:W6 2537:- 2527:W7 2521:W2 2522:W3 2524:W5"

queue_status() {
    local depth=${AM_P3_REPORT_DEPTH:-1} item n label b status taken=0
    for item in ${AM_P3_REPORT_QUEUE:-$DEFAULT_QUEUE}; do
        n=${item%%:*} label=${item#*:}
        [ "$label" = "$item" ] && label=-
        b="origin/go/$n"
        if ! git rev-parse -q --verify "$b" >/dev/null; then
            status=missing
        elif in_main "$b"; then
            status=in_main
        elif [ "$taken" -lt "$depth" ]; then
            status=next
            taken=$((taken + 1))
        else
            status=waiting
        fi
        printf '%s\t%s\t%s\t%s\n' "$b" "$n" "$label" "$status"
    done
}

queue_json() {
    queue_status | jq -Rn '[inputs | split("\t") | {branch: .[0], ticket: ("#" + .[1]), wire: .[2], status: .[3]}]'
}

gate_and_render() {
    jq -r -f "$ROOT/scripts/go-p3-shadow-report.jq" "$1"
}

publish_report() {
    local report=$1 dir=$2 md json old=""
    local dst_md="$dir/go-p3-shadow-report.md" dst_json="$dir/go-p3-shadow-report.json"
    md=$(mktemp "$dir/.go-p3-shadow-report.md.XXXXXX") || return 1
    json=$(mktemp "$dir/.go-p3-shadow-report.json.XXXXXX") || { rm -f "$md"; return 1; }
    if ! gate_and_render "$report" >"$md" || ! [ -s "$md" ] || ! jq -e . "$report" >"$json"; then
        rm -f "$md" "$json"
        return 1
    fi
    chmod 644 "$md" "$json"
    if [ -e "$dst_json" ]; then
        old=$(mktemp "$dir/.go-p3-shadow-report.json.old.XXXXXX") || { rm -f "$md" "$json"; return 1; }
        cp -p "$dst_json" "$old" || { rm -f "$md" "$json" "$old"; return 1; }
    fi
    if ! mv -fT "$json" "$dst_json"; then
        rm -f "$md" "$json" "$old"
        return 1
    fi
    if ! mv -fT "$md" "$dst_md"; then
        if [ -n "$old" ]; then mv -fT "$old" "$dst_json"; else rm -f "$dst_json"; fi
        rm -f "$md"
        return 1
    fi
    rm -f "$old"
    return 0
}

go_events_for() {
    local log=$1 pkg=$2
    jq -c --arg pkg "$pkg" 'select((.Package // "") | endswith($pkg)) | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | {test: .Test, status: .Action}' "$log" 2>/dev/null |
        jq -sc 'unique_by(.test)'
}

go_output_for() {
    jq -rs --arg pkg "$1" '[.[] | select((.Package // "") | endswith($pkg)) | select(.Action == "output") | .Output] | add // ""' "$2" 2>/dev/null || true
}

package_failed_to_build() {
    jq -rs --arg pkg "$1" '(any(.[]; ((.Package // "") | endswith($pkg)) and .Action == "fail" and .Test == null) and (any(.[]; ((.Package // "") | endswith($pkg)) and .Test != null) | not)) or (any(.[]; (.Package // "") | endswith($pkg)) | not)' "$2" 2>/dev/null || echo true
}

cleanup() {
    [ -n "${P3_WORK:-}" ] || return 0
    if [ "${P3_KEEP:-0}" = 1 ]; then
        echo "保留：$P3_WORK" >&2
        return 0
    fi
    git -C "$ROOT" worktree remove --force "$P3_WORK/tree" >/dev/null 2>&1 || true
    git -C "$ROOT" worktree remove --force "$P3_WORK/supervisor" >/dev/null 2>&1 || true
    rm -rf "${P3_WORK:?}"
}

run_go() {
    local tree=$1 out=$2
    shift 2
    [ -n "${AM_P3_REPORT_GO:-}" ] || [ -x "$tree/scripts/go-remote.sh" ] || cp "$ROOT/scripts/go-remote.sh" "$tree/scripts/go-remote.sh"
    local -a runner
    read -r -a runner <<<"${AM_P3_REPORT_GO:-$tree/scripts/go-remote.sh go}"
    local rc=0
    (cd "$tree/godaemon" && timeout "${AM_P3_REPORT_TIMEOUT:-1500}" "${runner[@]}" test -json -count=1 -timeout 20m "$@" >"$out.raw" 2>"$out.err") || rc=$?
    grep '^{' "$out.raw" >"$out" || true
    return "$rc"
}

build_errors() {
    cat "$@" | jq -c 'select(.Action == "build-output") | {pkg: (.ImportPath // "" | split(" ")[0] | sub("^github.com/[^/]+/[^/]+/godaemon/"; "")), line: (.Output | rtrimstr("\n"))} | select(.line != "" and (.line | startswith("#") | not))' 2>/dev/null |
        jq -sc 'group_by(.pkg) | map({pkg: .[0].pkg, count: length, first: (map(.line) | .[0:5])})'
}

assemble_tree() {
    local int=$1
    shift
    local -A skip=()
    local b
    for b in "$@"; do skip[$b]=1; done
    local extra=${AM_P3_REPORT_EXTRA-origin/go/2505 origin/go/2528}
    local -a order=()
    while IFS=$'\t' read -r b _ _ st; do [ "$st" = next ] && order+=("$b"); done < <(queue_status)
    for b in $extra; do
        in_main "$b" || order+=("$b")
    done
    local -A seen=()
    for b in "${order[@]}"; do
        [ -n "${seen[$b]:-}" ] && continue
        seen[$b]=1
        local sha status files="" cf=()
        sha=$(git rev-parse "$b" 2>/dev/null || echo "")
        if [ -z "$sha" ]; then
            status=missing
        elif [ -n "${skip[$b]:-}" ]; then
            status=build_break
        elif git -C "$int" merge -q --no-edit "$b" >/dev/null 2>&1; then
            status=merged
        else
            mapfile -t cf < <(git -C "$int" diff --name-only --diff-filter=U)
            files=$(printf '%s\n' "${cf[@]}")
            if [ "${#cf[@]}" -gt 0 ] && ! conflict_needs_skip "${cf[@]}"; then
                (cd "$int" && union_resolve "${cf[@]}" && git commit -q --no-edit)
                status=merged_union
            else
                git -C "$int" merge --abort
                status=conflict
            fi
        fi
        MERGES=$(jq -c --arg b "$b" --arg sha "$sha" --arg st "$status" --arg files "$files" \
            '. + [{branch: $b, sha: $sha, status: $st, conflicts: ($files | split("\n") | map(select(. != "")))}]' <<<"$MERGES")
    done
}

prepare_tree() {
    local int=$1 cmd="$1/godaemon/cmd/agents-managerd-go" contract="$1/godaemon/contract"
    HAS_CORE=0 HAS_SCENARIOS=0
    if [ -f "$cmd/wire.go" ] && grep -q '^func buildCore' "$cmd/wire.go" && grep -qs '^func shadowOptions' "$cmd"/*_test.go; then
        HAS_CORE=1
        cp "$ROOT/godaemon/cmd/agents-managerd-go/p3report_snapshot_test.go" "$ROOT/godaemon/cmd/agents-managerd-go/p3tables_test.go" "$cmd/"
    else
        rm -f "$cmd/p3report_snapshot_test.go"
    fi
    if grep -qs '^var shadowScenarios' "$contract/p3_shadow_test.go"; then
        HAS_SCENARIOS=1
        cp "$ROOT/godaemon/contract/p3report_snapshot_test.go" "$contract/"
    else
        rm -f "$contract/p3report_snapshot_test.go"
    fi
}

build_breakers() {
    local int=$1 log=$2
    local -a pkgs=() dirs=()
    mapfile -t pkgs < <(jq -r 'select(.Action == "build-output") | .Output' "$log" | grep -oE '^[[:space:]]*[A-Za-z0-9_./-]+\.go:[0-9]+' | sed -E 's/^[[:space:]]*//; s/:[0-9]+$//; s#/[^/]*$##' | sort -u)
    [ "${#pkgs[@]}" -gt 0 ] || return 0
    local p
    for p in "${pkgs[@]}"; do
        dirs+=("godaemon/$p")
        while read -r dep; do dirs+=("godaemon/$dep"); done < <(
            cat "$int/godaemon/$p"/*.go 2>/dev/null | grep -oE '"github\.com/[^/"]+/[^/"]+/godaemon/[^"]+"' | sed -E 's#^"github\.com/[^/]+/[^/]+/godaemon/##; s#"$##' | sort -u)
    done
    jq -r '.[] | select(.status == "merged" or .status == "merged_union") | .branch' <<<"$MERGES" | while read -r b; do
        [ -n "$(git diff --name-only "$(p3_base)...$b" -- "${dirs[@]}" | grep -E '\.go$' | grep -v '_test\.go$')" ] && echo "$b" || true
    done
}

soak_input() {
    local f=${AM_P3_SOAK_REPORT:-$1/go-p3-soak.json}
    if [ -f "$f" ]; then jq -c . "$f"; else echo null; fi
}

main() {
    local ref="" out_dir="$ROOT/reports" keep=0
    while [ $# -gt 0 ]; do
        case "$1" in
            --ref) ref=$2; shift 2 ;;
            --out-dir) out_dir=$2; shift 2 ;;
            --keep) keep=1; shift ;;
            -h | --help) usage; exit 0 ;;
            *) usage; exit 2 ;;
        esac
    done
    command -v jq >/dev/null || { echo "需要 jq" >&2; exit 2; }
    cd "$ROOT"
    git fetch -q origin

    local work int
    work=$(mktemp -d "${TMPDIR:-/tmp}/p3report.XXXXXX")
    int="$work/tree"
    P3_WORK=$work P3_KEEP=$keep
    trap cleanup EXIT

    local base_ref=${ref:-$(p3_base)}
    local sup_tree=$int sup_ref=${ref:-${AM_P3_REPORT_SUPERVISOR_REF:-origin/go/2506}}
    local has_supervisor_shadow=0
    if [ -z "$ref" ]; then
        sup_tree="$work/supervisor"
        git worktree add -q --detach "$sup_tree" "$sup_ref"
    fi
    [ -f "$sup_tree/godaemon/internal/supervisor/shadow_test.go" ] && has_supervisor_shadow=1

    local log="$work/go-test.jsonl" sup_log="$work/supervisor.jsonl" go_rc=0 sup_rc=0 sup_pid=""
    if [ "$sup_tree" != "$int" ]; then
        run_go "$sup_tree" "$sup_log" -run 'TestShadowReplay' ./internal/supervisor &
        sup_pid=$!
    fi

    local -a excluded=()
    local attempt
    for attempt in 1 2; do
        git worktree add -q --detach "$int" "$base_ref"
        MERGES='[]'
        [ -z "$ref" ] && assemble_tree "$int" "${excluded[@]}"
        prepare_tree "$int"
        local -a pkgs=(./cmd/agents-managerd-go ./contract)
        [ "$sup_tree" = "$int" ] && pkgs+=(./internal/supervisor)
        go_rc=0
        run_go "$int" "$log" -tags p3report \
            -run 'TestP3ReportSnapshot|TestP3TableSumsDetectSameSizeUpdate|TestP3ReportScenarioTable|TestP3PendingListCoversEveryUnportedRoute|TestP3ScopeMatrixAgreesWithRust|TestP3WebSocketMatrixAgreesWithRust|TestP3SSEMatrixAgreesWithRust|TestP3SharePortalSSEIsStillPending|TestShadowReplay' \
            "${pkgs[@]}" || go_rc=$?
        [ -n "$ref" ] || [ "$attempt" = 2 ] && break
        local -a breakers=()
        mapfile -t breakers < <(build_breakers "$int" "$log")
        [ "${#breakers[@]}" -gt 0 ] || break
        excluded=("${breakers[@]}")
        cp "$log" "$work/go-test.first.jsonl"
        git worktree remove --force "$int"
    done
    if [ -n "$sup_pid" ]; then
        wait "$sup_pid" || sup_rc=$?
    else
        sup_log=$log
    fi
    local cmd="$int/godaemon/cmd/agents-managerd-go"
    local first_errors='[]'
    [ -f "$work/go-test.first.jsonl" ] && first_errors=$(build_errors "$work/go-test.first.jsonl")

    local snapshot scenarios routes_line
    snapshot=$(go_output_for agents-managerd-go "$log" | sed -n 's/^P3REPORT //p' | head -1)
    scenarios=$(go_output_for /contract "$log" | sed -n 's/^P3SCENARIOS //p' | head -1)
    routes_line=$(go_output_for /contract "$log" | grep -oE '[0-9]+ routes: Go [0-9]+, pending [0-9]+' | head -1 || true)

    local matrix_log=$log matrix_source=integration
    if [ -n "${AM_P3_MATRIX_LOG:-}" ] && [ -f "$AM_P3_MATRIX_LOG" ]; then
        matrix_log="$work/matrix.jsonl"
        grep '^{' "$AM_P3_MATRIX_LOG" >"$matrix_log" || true
        matrix_source=AM_P3_MATRIX_LOG
    fi
    local matrix_tests matrix_out
    matrix_tests=$(go_events_for "$matrix_log" /contract | jq -c '[.[] | select(.test | test("^TestP3(ScopeMatrix|WebSocketMatrix|SSEMatrix|SharePortalSSE)"))]')
    matrix_out=$(go_output_for /contract "$matrix_log" | grep -E 'requests; Go answered|diffs \(|AM_P2_RUST_BIN' | head -20 || true)

    local shadow_json='null' shadow_source=none
    if [ -n "${AM_P3_SHADOW_REPORT:-}" ] && [ -f "$AM_P3_SHADOW_REPORT" ]; then
        shadow_json=$(jq -c . "$AM_P3_SHADOW_REPORT")
        shadow_source=AM_P3_SHADOW_REPORT
    elif [ -n "${AM_P3_SHADOW_BUNDLES:-}" ] && [ -d "$AM_P3_SHADOW_BUNDLES" ] && [ "$HAS_SCENARIOS" = 1 ]; then
        (cd "$int/godaemon" && AM_P3_SHADOW_REPORT="$work/shadow.json" timeout 1200 "${GO:-go}" test -count=1 -run 'TestP3ShadowScenarios$' ./contract >"$work/shadow.log" 2>&1) || true
        if [ -f "$work/shadow.json" ]; then
            shadow_json=$(jq -c . "$work/shadow.json")
            shadow_source=local_replay
        else
            shadow_source=replay_failed
        fi
    fi

    local table_selftest
    table_selftest=$(go_events_for "$log" agents-managerd-go | jq -r '[.[] | select(.test == "TestP3TableSumsDetectSameSizeUpdate") | .status] | .[0] // "not_run"')
    local sup_tests
    sup_tests=$(go_events_for "$sup_log" /internal/supervisor | jq -c '[.[] | select(.test | test("^TestShadowReplay"))]')

    local ports_tsv events_tsv
    ports_tsv=$(parse_go_map '[a-z]+PendingPorts' "$cmd"/wire_dom_*.go | tsv_to_object)
    events_tsv=null
    grep -qs '^var pendingEventInputs = ' "$cmd/wire_events.go" && events_tsv=$(parse_go_map pendingEventInputs "$cmd/wire_events.go" | tsv_to_object)

    local routes_json
    routes_json=$(pending_routes "$int/godaemon/contract/fixtures/p3_pending")

    local report="$work/report.json"
    jq -n \
        --arg generated "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
        --arg ref "$base_ref" --arg base_sha "$(git rev-parse "$base_ref")" --arg program_tree "$(program_tree "$int")" --arg mode "$([ -n "$ref" ] && echo ref || echo integration)" \
        --arg main_sha "$(git rev-parse origin/main)" \
        --argjson merges "$MERGES" --argjson first_errors "$first_errors" --argjson queue "$(queue_json)" \
        --argjson soak "$(soak_input "$out_dir")" \
        --argjson has_core "$HAS_CORE" --argjson has_scenarios "$HAS_SCENARIOS" --argjson has_sup "$has_supervisor_shadow" \
        --argjson go_rc "$go_rc" \
        --argjson ports "$ports_tsv" --argjson events "$events_tsv" \
        --argjson unported "$(unported_counts "$int/godaemon")" \
        --argjson ledger "$(unported_ledger)" --arg table_selftest "$table_selftest" \
        --argjson routes "$routes_json" \
        --arg routes_line "$routes_line" \
        --argjson snapshot "${snapshot:-null}" \
        --argjson scenarios "${scenarios:-null}" \
        --argjson matrix_tests "${matrix_tests:-[]}" --arg matrix_out "$matrix_out" --arg matrix_source "$matrix_source" \
        --argjson shadow "$shadow_json" --arg shadow_source "$shadow_source" \
        --argjson sup_tests "${sup_tests:-[]}" \
        --argjson sup_build_failed "$(package_failed_to_build /internal/supervisor "$sup_log")" \
        --arg sup_ref "$sup_ref" --argjson sup_rc "$sup_rc" \
        --argjson build_errors "$(build_errors "$log" "$sup_log")" \
        -f "$ROOT/scripts/go-p3-shadow-report-build.jq" >"$report"

    mkdir -p "$out_dir"
    publish_report "$report" "$out_dir" || { echo "報告產生失敗，保留原本的報告" >&2; exit 1; }
    jq -r '.summary | to_entries[] | "\(.key)\t\(.value)"' "$report"
    echo "寫入：$out_dir/go-p3-shadow-report.md、$out_dir/go-p3-shadow-report.json" >&2
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    main "$@"
fi
