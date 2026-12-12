#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-p3-soak.sh [--duration 1h] [--ref <git ref>] [--out-dir <目錄>] [--keep]
  P3 Gate 2 第 3 項：1 小時隔離壓測。整合樹與 go-p3-shadow-report.sh 相同（origin/main＋合流佇列的下一張），
  另合 AM_P3_SOAK_FIXTURE_REF（預設 origin/go/2504，取 2r 的錄製 fixture）。
  在建置機（預設 scripts/go-remote.sh go）或本機（AM_P3_REPORT_GO=go）以 -tags p3soak 跑 TestP3Soak：
  testdb 建的臨時資料目錄＋VACUUM 出來的 shadow DB 起 daemon（--shadow-db --shadow-run --port <隨機可用埠>，上游是測試內的假 Rust），
  循環重放錄製的 HTTP 請求並以 AM_P3_SOAK_READERS（預設 8）個 worker 並發打 Go 的讀取路由；
  每 AM_P3_SOAK_SAMPLE（預設 10s）記 goroutine、RSS、heap、fd、DB 大小、錯誤數，結束後依門檻判定。
  正式 7788 與正式資料不碰；資料目錄與 DB 複本都在測試的 TempDir，跑完即刪。
  AM_P3_SOAK_FIXTURES：額外錄製目錄（含 trace.jsonl，可選 init.sql；冒號分隔）。go/2528 的 bundle 在 repo 外，只能本機跑時加。
  產出 <out-dir>/go-p3-soak.json（預設 reports/），go-p3-shadow-report.sh 會帶進 Gate 2 第 3 項。
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/go-p3-shadow-report.sh
. "$ROOT/scripts/go-p3-shadow-report.sh"

HOOK_FIXTURE=internal/lifecycle/hookproc/testdata/shadow/hooks

soak_main() {
    local ref="" out_dir="$ROOT/reports" keep=0 duration=${AM_P3_SOAK_DURATION:-1h}
    while [ $# -gt 0 ]; do
        case "$1" in
            --duration) duration=$2; shift 2 ;;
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
    work=$(mktemp -d "${TMPDIR:-/tmp}/p3soak.XXXXXX")
    int="$work/tree"
    P3_WORK=$work P3_KEEP=$keep
    trap cleanup EXIT

    local base_ref=${ref:-$(p3_base)} fixture_ref=""
    git worktree add -q --detach "$int" "$base_ref"
    MERGES='[]'
    if [ -z "$ref" ]; then
        fixture_ref=${AM_P3_SOAK_FIXTURE_REF:-origin/go/2504}
        AM_P3_REPORT_EXTRA="$fixture_ref" assemble_tree "$int"
    fi
    local tree
    tree=$(jq -n --arg base_ref "$base_ref" --arg base_sha "$(git rev-parse "$base_ref")" --arg program_tree "$(program_tree "$int")" --arg fixture_ref "$fixture_ref" --argjson merges "$MERGES" \
        '{base_ref: $base_ref, base_sha: $base_sha, program_tree: $program_tree, fixture_ref: $fixture_ref, merges: $merges}')
    local cmd="$int/godaemon/cmd/agents-managerd-go"
    if ! grep -qs -- '"shadow-run"' "$cmd/main.go"; then
        jq -n --argjson tree "$tree" '$tree + {pass: false, go_test_exit: null, run_error: "整合樹的 daemon 沒有 --shadow-db／--shadow-run（W0 #2517 還沒合進來）", duration_seconds: 0, checks: [], samples: []}' >"$work/soak.json"
    else
        cp "$ROOT/godaemon/cmd/agents-managerd-go/p3soak_test.go" "$ROOT/godaemon/cmd/agents-managerd-go/p3tables_test.go" "$cmd/"
        local -a fixtures=()
        [ -f "$int/godaemon/$HOOK_FIXTURE/trace.jsonl" ] && fixtures+=("../../$HOOK_FIXTURE")
        local extra
        IFS=: read -r -a extra <<<"${AM_P3_SOAK_FIXTURES:-}"
        fixtures+=("${extra[@]}")
        local secs timeout_secs
        secs=$(soak_seconds "$duration")
        timeout_secs=$((secs + 1500))
        local log="$work/soak.jsonl"
        local -a gocmd
        if [ -n "${AM_P3_REPORT_GO:-}" ]; then
            read -r -a gocmd <<<"$AM_P3_REPORT_GO"
        else
            [ -x "$int/scripts/go-remote.sh" ] || cp "$ROOT/scripts/go-remote.sh" "$int/scripts/go-remote.sh"
            gocmd=("$int/scripts/go-remote.sh" go)
        fi
        local fixture_list rc=0
        fixture_list=$(IFS=:; echo "${fixtures[*]}")
        local -a envs=(env AM_P3_SOAK_DURATION="$duration" AM_P3_SOAK_FIXTURES="$fixture_list")
        local v
        for v in AM_P3_SOAK_SAMPLE AM_P3_SOAK_WARMUP AM_P3_SOAK_READERS; do
            [ -n "${!v:-}" ] && envs+=("$v=${!v}")
        done
        local -a full
        if [ -n "${AM_P3_REPORT_GO:-}" ]; then
            full=("${envs[@]}" "${gocmd[@]}")
        else
            full=("${gocmd[0]}" "${envs[@]}" "${gocmd[@]:1}")
        fi
        (cd "$int/godaemon" && timeout "$timeout_secs" "${full[@]}" test -json -count=1 -tags p3soak -timeout "$((secs + 1200))s" -run '^TestP3Soak$' ./cmd/agents-managerd-go \
            >"$log.raw" 2>"$log.err") || rc=$?
        grep '^{' "$log.raw" >"$log" || true
        local line
        line=$(go_output_for agents-managerd-go "$log" | sed -n 's/^P3SOAK //p' | head -1)
        if [ -n "$line" ]; then
            jq --argjson tree "$tree" --argjson rc "$rc" '. + $tree + {go_test_exit: $rc}' <<<"$line" >"$work/soak.json"
        else
            jq -n --argjson tree "$tree" --argjson rc "$rc" --argjson build "$(build_errors "$log")" \
                '$tree + {pass: false, go_test_exit: $rc, run_error: "壓測沒有產出（go test 結束碼 \($rc)）", build_errors: $build, duration_seconds: 0, checks: [], samples: []}' >"$work/soak.json"
        fi
    fi
    mkdir -p "$out_dir"
    cp "$work/soak.json" "$out_dir/go-p3-soak.json"
    jq -r '"pass=\(.pass) duration=\(.duration_seconds) requests=\(.requests // 0)", ((.checks // [])[] | "\(if .pass then "ok  " else "FAIL" end) \(.name) \(.value) \(if .name == "負載有跑" then "≥" else "≤" end) \(.limit) \(.unit)"), (.run_error // empty)' "$out_dir/go-p3-soak.json"
    echo "寫入：$out_dir/go-p3-soak.json（重跑 scripts/go-p3-shadow-report.sh 帶進報告）" >&2
}

soak_seconds() {
    local d=$1 total=0 n unit
    while [[ $d =~ ^([0-9]+)([hms])(.*)$ ]]; do
        n=${BASH_REMATCH[1]} unit=${BASH_REMATCH[2]} d=${BASH_REMATCH[3]}
        case "$unit" in
            h) total=$((total + n * 3600)) ;;
            m) total=$((total + n * 60)) ;;
            s) total=$((total + n)) ;;
        esac
    done
    [ -z "$d" ] && [ "$total" -gt 0 ] || { echo "看不懂的時長：$1（用 1h、30m、90s 這類寫法）" >&2; return 2; }
    echo "$total"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    soak_main "$@"
fi
