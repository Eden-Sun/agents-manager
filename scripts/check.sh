#!/usr/bin/env bash
set -euo pipefail


ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

STEP_NAME=""
STEP_AT=0
STEP_CLOCK=""
step_end() {
    [ -n "$STEP_NAME" ] || return 0
    printf '<== %s 秒（%s 開始）：%s\n' "$((SECONDS - STEP_AT))" "$STEP_CLOCK" "$STEP_NAME" || true
    STEP_NAME=""
}
step() {
    step_end
    STEP_NAME="$*"
    STEP_AT=$SECONDS
    STEP_CLOCK="$(date +%H:%M:%S)"
    printf '\n==> %s\n' "$*"
}

if [ -f "$ROOT/scripts/check-stats.sh" ]; then
    . "$ROOT/scripts/check-stats.sh"
    STATS_MODE="${1:-default}"
else
    stats_timed() { shift; "$@"; }
fi

if [ -f "$ROOT/scripts/race-shards.sh" ]; then
    . "$ROOT/scripts/race-shards.sh"
fi
if ! declare -F go_test_retrying >/dev/null 2>&1; then
    go_test_retrying() { "$@"; }
fi
if [ -f "$ROOT/scripts/check-queue.sh" ]; then
    . "$ROOT/scripts/check-queue.sh"
fi



CANARY_DIR=""
DISK_LOW_KB=2097152
on_exit() {
    local rc=$? avail_kb
    trap '' PIPE
    set +e
    if declare -F check_queue_release >/dev/null 2>&1; then
        check_queue_release
    fi
    if [ -n "${CANARY_DIR}" ]; then
        if [ -s "${CANARY_DIR}/hits.log" ]; then
            echo "!! 中斷前有測試真的叫到破壞性指令（已被擋下）：" >&2
            cat "${CANARY_DIR}/hits.log" >&2
        fi
        /bin/rm -rf "${CANARY_DIR}"
    fi
    if declare -F go_cache_finish >/dev/null 2>&1; then go_cache_finish "$rc"; fi
    step_end
    if [ "$rc" != 0 ]; then
        avail_kb="$(df -Pk "$ROOT" 2>/dev/null | awk 'NR==2 {print $4}')"
        if [ -n "${avail_kb:-}" ] && [ "$avail_kb" -lt "$DISK_LOW_KB" ] 2>/dev/null; then
            printf '\n!! 失敗時磁碟只剩 %s MB（No space left on device）：這次紅很可能是磁碟滿了，不是程式碼；清出空間（例如不用的 worktree 的 target/）後重跑。\n' "$((avail_kb / 1024))" >&2
        fi
    fi
    if declare -F stats_finish >/dev/null 2>&1; then stats_finish "$rc"; fi
    exit "$rc"
}
trap on_exit EXIT

load_gate() {
    [ -n "${CHECK_MAX_LOAD:-}" ] || return 0
    step "負載閘：1 分鐘負載 ≤ ${CHECK_MAX_LOAD} 才跑（最多等 ${CHECK_LOAD_TIMEOUT:-1800} 秒）"
    stats_timed STATS_LOAD bash scripts/wait-load.sh --max "${CHECK_MAX_LOAD}" --timeout "${CHECK_LOAD_TIMEOUT:-1800}"
    unset CHECK_MAX_LOAD
}
if [ "${1:-default}" != changed ] && [ "${1:-default}" != quick ]; then
    load_gate
fi

web_install() {
    step "web: bun install --frozen-lockfile"
    (cd web && bun install --frozen-lockfile)
}
web_build() {
    step "web: vite build"
    (cd web && bunx vite build)
}
web_verify() {
    step "web: typecheck（TypeScript 7，app 與 vite config 一次檢查）"
    (cd web && bun run typecheck)
    step "web: oxlint src"
    (cd web && bunx oxlint src)
    step "web: bun test（scripts/web-test-shards.sh：N 個 shard 平行，CHECK_WEB_SHARDS=1 退回單程序）"
    bash scripts/web-test-shards.sh
}
check_web() {
    if [ -f "$ROOT/scripts/web-check-remote.sh" ]; then
        local rc=0
        bash "$ROOT/scripts/web-check-remote.sh" || rc=$?
        [ "$rc" = 75 ] || return "$rc"
    fi
    web_install; web_verify; web_build
}
check_web_bundle() { web_install; web_build; }
check_web_verify() { web_verify; }



check_ob() {
    step "repo: 沒有被追蹤的 Python bytecode"
    local tracked
    tracked="$(git ls-files -- '*.pyc' '*__pycache__*')"
    if [ -n "$tracked" ]; then
        printf '這些 bytecode 被 git 追蹤，請 git rm --cached：\n%s\n' "$tracked" >&2
        exit 1
    fi
    step "OB: queue/operator contracts"
    python3 -B scripts/ob_test.py
    step "OB: browser transport contracts"
    node --test scripts/ob_browser_test.mjs
    bash -n scripts/chatgpt-consult.sh
}

run_ops_test() {
    if grep -q 'ops-test-guard\.sh' "$1" && scripts/ops/ops-sandbox.sh true 2>/dev/null; then
        AM_CANARY_TEST="$1" scripts/ops/ops-sandbox.sh bash "$1" ${2+"$2"}
        return
    fi
    case "$1" in
        *.py) AM_CANARY_TEST="$1" python3 -B "$1" ;;
        *) AM_CANARY_TEST="$1" bash "$1" ${2+"$2"} ;;
    esac
}
check_ops() {
    local -x AGM_WEB_CHECK_LOCAL=1
    local t selected=__all__
    if [ -n "${1:-}" ] && [ -f scripts/ci-ops-tests.py ]; then
        selected="$(printf '%s\n' "$1" | python3 -B scripts/ci-ops-tests.py)" || selected=__all__
        [ -n "$selected" ] || selected=__all__
    fi
    step "ops: shell 變數後面緊接非 ASCII 字元"
    scripts/ops/lint-shell-vars.sh
    if command -v bun >/dev/null 2>&1; then
        for t in scripts/ops/*.ts; do
            step "ops: bun 載得進 $t"
            bun build --target=bun "$t" --outfile=/dev/null >/dev/null
        done
    else
        step "ops: 沒有 bun，跳過 scripts/ops/*.ts 的載入檢查"
    fi

    step "ops: canary lint（PATH 覆寫／env -i）"
    scripts/ops/destructive-canary.sh lint

    local canary
    canary="${TMPDIR:-/tmp}/am-canary-$$"
    CANARY_DIR="${canary}"
    eval "$(scripts/ops/destructive-canary.sh arm "${canary}")"
    if [ -z "${AM_CANARY_DIR:-}" ] || [ ! -x "${AM_CANARY_DIR}/am-canary-probe" ]; then
        echo "destructive-canary arm 失敗：護欄沒有裝起來，不能在沒有保護的情況下跑 ops 測試" >&2
        exit 1
    fi
    local tests=() slowest=(scripts/ops/release-triage-kick_test.sh scripts/ops/cutover-to-host_test.sh
        scripts/ops/daemon-update-kick_test.sh scripts/ops/daemon-swap-roster_test.sh
        scripts/ops/daemon-swap_test.sh scripts/ops/daemon-swap-probe_test.sh scripts/ops/ubuntu-ci_test.sh
        scripts/agm_test.py scripts/ops/project-transfer_test.sh scripts/ops/dev-server-kick_test.sh
        scripts/ops/daemon-guard_test.sh scripts/ops/ci-watch-kick_test.sh)
    for t in "${slowest[@]}" scripts/*_test.sh scripts/ops/*_test.sh scripts/agm_test.py; do
        [ -f "$t" ] || continue
        case " ${tests[*]:-} " in *" $t "*) continue ;; esac
        if [ "$selected" != __all__ ] && ! grep -qxF -- "$t" <<<"$selected"; then continue; fi
        tests+=("$t")
    done
    if [ "$selected" = __all__ ]; then
        echo "ops 測試：__all__（全部 ${#tests[@]} 支）"
    else
        echo "ops 測試：選中 ${#tests[@]} 支：${tests[*]:-}"
    fi
    local jobs="${CHECK_OPS_JOBS:-}"
    if [ -z "$jobs" ]; then
        jobs="$(bash scripts/ops/ops-jobs.sh)"
    fi
    if [ "$jobs" -le 1 ] || [ "${#tests[@]}" -le 1 ]; then
        for t in "${tests[@]}"; do
            step "ops: $t"
            case "$t" in
                scripts/go-test-reuse_test.sh) run_ops_test "$t" nosandbox ;;
                *) run_ops_test "$t" ;;
            esac
        done
    else
        local logdir
        logdir="$(mktemp -d "${TMPDIR:-/tmp}/am-ops-tests.XXXXXX")"
        local i=0 failed=() pids=()
        for t in "${tests[@]}"; do
            case "$t" in
                scripts/go-test-reuse_test.sh) (run_ops_test "$t" nosandbox) > "$logdir/$i.log" 2>&1 & ;;
                *) (run_ops_test "$t") > "$logdir/$i.log" 2>&1 & ;;
            esac
            pids+=("$!")
            i=$((i + 1))
            while [ "$(jobs -rp | wc -l)" -ge "$jobs" ]; do sleep 0.2; done
        done
        i=0
        for t in "${tests[@]}"; do
            wait "${pids[$i]}" || failed+=("$t")
            step "ops: $t"
            cat "$logdir/$i.log"
            i=$((i + 1))
        done
        /bin/rm -rf "$logdir"
        printf '\n==> ops：%s 支測試、%s 個同時跑\n' "${#tests[@]}" "$jobs"
        if [ "${#failed[@]}" -gt 0 ]; then
            printf '!! 紅的 ops 測試：%s（往上找該支的輸出；要序列重跑：CHECK_OPS_JOBS=1 scripts/check.sh ops）\n' "${failed[*]}" >&2
            exit 1
        fi
    fi
    if ! scripts/ops/destructive-canary.sh hits "${canary}"; then
        echo "上面這些測試真的叫到了破壞性指令（已被擋下，但那條路要修）：見 scripts/ops/destructive-canary.sh" >&2
        /bin/rm -rf "${canary}"
        CANARY_DIR=""
        exit 1
    fi
    /bin/rm -rf "${canary}"
    CANARY_DIR=""
    echo "canary 乾淨：沒有任何測試叫到 $(scripts/ops/destructive-canary.sh cmds)"
}

go_cross() {
    gorun env GOOS="$1" CGO_ENABLED=0 go build ./... &&
        gorun env GOOS="$1" CGO_ENABLED=0 go vet ./...
}

go_logged() {
    local out="$1" rc=0
    shift
    local t0=$SECONDS at
    at="$(date +%H:%M:%S)"
    ("$@") >"$out.log" 2>&1 || rc=$?
    echo "$rc" >"$out.rc"
    { echo "$at $((SECONDS - t0))" >"$out.time"; } 2>/dev/null || true
}

GO_MISSING_TOOLS=" "
go_static_names=("go vet ./..." "staticcheck ./..." "exhaustive ./..." "GOOS=linux CGO_ENABLED=0 go build ./... 與 go vet ./..." "GOOS=darwin CGO_ENABLED=0 go build ./... 與 go vet ./..." "GOOS=windows CGO_ENABLED=0 go build ./... 與 go vet ./...")

go_linter() {
    case "$GO_MISSING_TOOLS" in
        *" $1 "*) echo "go: 略過（缺 $1）" ;;
        *) gorun "$@" ;;
    esac
}

go_static_step() {
    case "$1" in
        0) gorun go vet ./... ;;
        1) go_linter staticcheck ./... ;;
        2) go_linter exhaustive ./... ;;
        3) go_cross linux ;;
        4) go_cross darwin ;;
        5) go_cross windows ;;
    esac
}

go_static_parallel() {
    local dir i
    local -a failed=()
    dir="$(mktemp -d "${TMPDIR:-/tmp}/am-go-static.XXXXXX")"
    go_logged "$dir/0" go_static_step 0 &
    go_logged "$dir/1" go_static_step 1 &
    go_logged "$dir/2" go_static_step 2 &
    {
        for i in 3 4 5; do
            go_logged "$dir/$i" go_static_step "$i"
        done
    } &
    wait
    for i in "${!go_static_names[@]}"; do
        step_end
        local at="?" took="?"
        read -r at took <"$dir/$i.time" || true
        printf '\n==> go: %s\n' "${go_static_names[$i]}"
        cat "$dir/$i.log" || true
        printf '<== %s 秒（%s 開始）：go: %s\n' "$took" "$at" "${go_static_names[$i]}" || true
        [ "$(cat "$dir/$i.rc" 2>/dev/null)" = 0 ] || failed+=("${go_static_names[$i]}")
    done
    /bin/rm -rf "$dir"
    [ "${#failed[@]}" -eq 0 ] && return 0
    printf '!! go 靜態檢查失敗：%s\n' "${failed[@]}" >&2
    return 1
}

go_add_guards() {
    local out
    out="$(bash "$ROOT/scripts/check-go-ci-plan.sh" --add-guards)" || out=""
    case "$out" in
        "" | FALLBACK\ *)
            echo "go: 守門清單 scripts/ci-go-guards.txt 用不了（${out:-沒有輸出}）：拒絕放行" >&2
            return 1
            ;;
    esac
    printf '%s\n' "$out"
}

go_reuse_needed() {
    [ -z "${1:-}" ] && return 0
    grep -qE 'scripts/(race-shards\.sh|go-test-reuse_test\.sh|go-test-mtimes\.py|go-uncached\.txt|check\.sh)$' <<<"$1"
}

go_reuse_sandbox() {
    step "go: go-test-reuse 沙箱段（沙箱快取路徑）"
    bash "$ROOT/scripts/go-test-reuse_test.sh" sandbox
}

check_go() {
    local mode="${1:-strict}" files="${2:-}" guards="${3:-}" guard_cmd="" t d
    local -a targets tools=(go gofmt staticcheck exhaustive)
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
    GO_MISSING_TOOLS=" "
    for t in "${tools[@]}"; do
        if ! command -v "$t" >/dev/null 2>&1; then
            if [ "$mode" = lenient ] && [ "$t" = go ]; then
                echo "go: 略過（缺 go）" >&2
                return 0
            fi
            if [ "$mode" = lenient ]; then
                echo "go: 缺 ${t}，只略過這一項，其餘 Go 檢查照跑" >&2
                GO_MISSING_TOOLS="${GO_MISSING_TOOLS}${t} "
                continue
            fi
            echo "go: 缺 ${t}（安裝與釘住版本見 docs/BUILD-CACHE.md「Go（遷移中）」）" >&2
            return 2
        fi
    done
    case "$GO_MISSING_TOOLS" in
        *" gofmt "*) ;;
        *)
            step "go: gofmt -l ./...（列出未格式化的檔案就失敗）"
            (
                cd godaemon
                unformatted="$(gofmt -l .)"
                if [ -n "$unformatted" ]; then
                    printf '%s\n' "$unformatted" >&2
                    echo "go: 以上檔案未 gofmt，請執行 cd godaemon && gofmt -w ." >&2
                    exit 1
                fi
            ) || return "$?"
            ;;
    esac
    gorun() { (cd godaemon && "$@"); }
    if declare -F go_cache_prepare >/dev/null 2>&1; then go_cache_prepare; fi
    go_static_parallel || return 1
    if go_reuse_needed "$files"; then go_reuse_sandbox || return 1; fi
    local pkgs="./..."
    if [ -n "$files" ]; then
        pkgs="$(printf '%s\n' "$files" | bash "$ROOT/scripts/check-go-affected.sh")"
    fi
    if [ -n "$guards" ] && [ "$pkgs" != "./..." ]; then
        pkgs="$({ printf '%s\n' "$pkgs"; sed -n 's/^RACE //p' <<<"$guards"; } | sed '/^$/d' | LC_ALL=C sort -u)"
        grep -q '/cmd/agents-managerd-go$' <<<"$pkgs" || guard_cmd="$(sed -n 's/^CMD_RUN //p' <<<"$guards")"
    fi
    if [ -z "$pkgs" ] && [ -z "$guard_cmd" ]; then
        echo "go: 改動沒有影響任何 Go 套件，略過 go test"
        return 0
    fi
    targets=()
    while IFS= read -r t; do
        if [ -n "$t" ]; then targets+=("$t"); fi
    done <<<"$pkgs"
    if [ "$pkgs" = "./..." ]; then STATS_PACKAGES=all; else STATS_PACKAGES=${#targets[@]}; fi
    step "go: go test -race ${targets[*]}"
    if ! declare -F run_go_race_tests >/dev/null 2>&1; then
        echo "go: 缺 scripts/race-shards.sh（race 分片函式），拒絕以未分片的方式跑 go test" >&2
        return 2
    fi
    if [ -z "$guard_cmd" ]; then
        run_go_race_tests "${targets[@]}"
        return
    fi
    local dir rc=0
    dir="$(mktemp -d "${TMPDIR:-/tmp}/am-go-guard.XXXXXX")"
    GO_CMD_LABEL="go (guards)" go_logged "$dir/cmd" go_quick_cmd 4 "$guard_cmd" 0 &
    local guard_pid=$!
    if [ "${#targets[@]}" -gt 0 ]; then run_go_race_tests "${targets[@]}" || rc=1; fi
    wait "$guard_pid"
    cat "$dir/cmd.log"
    [ "$(cat "$dir/cmd.rc" 2>/dev/null)" = 0 ] || rc=1
    /bin/rm -rf "$dir"
    return "$rc"
}

check_go_quick() {
    local files="${1:-}" plan="${2:-}" t d line cmd_run="" cmd_all=0 cores="${3:-4}"
    local -a race_pkgs=() tools=(go gofmt staticcheck exhaustive)
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
    GO_MISSING_TOOLS=" "
    for t in "${tools[@]}"; do
        if ! command -v "$t" >/dev/null 2>&1; then
            echo "go: 缺 ${t}（安裝與釘住版本見 docs/BUILD-CACHE.md）" >&2
            return 2
        fi
    done
    step "go: gofmt -l ./...（列出未格式化的檔案就失敗）"
    (
        cd godaemon
        unformatted="$(gofmt -l .)"
        if [ -n "$unformatted" ]; then
            printf '%s\n' "$unformatted" >&2
            echo "go: 以上檔案未 gofmt，請執行 cd godaemon && gofmt -w ." >&2
            exit 1
        fi
    ) || return "$?"
    gorun() { (cd godaemon && "$@"); }
    if declare -F go_cache_prepare >/dev/null 2>&1; then go_cache_prepare; fi
    go_static_parallel || return 1
    if [ -z "$plan" ] && [ -n "$files" ]; then
        plan="$(printf '%s\n' "$files" | bash "$ROOT/scripts/check-go-quick.sh")"
    fi
    while IFS= read -r line; do
        case "$line" in
            RACE\ *) race_pkgs+=("${line#RACE }") ;;
            CMD_RUN\ *) cmd_run="${line#CMD_RUN }" ;;
            CMD_ALL) cmd_all=1 ;;
        esac
    done <<<"$plan"
    STATS_PACKAGES=${#race_pkgs[@]}
    if [ -n "$cmd_run" ] || [ "$cmd_all" = 1 ]; then STATS_PACKAGES=$((STATS_PACKAGES + 1)); fi
    if go_reuse_needed "$files"; then go_reuse_sandbox || return 1; fi
    if [ "${#race_pkgs[@]}" -eq 0 ] && [ -z "$cmd_run" ] && [ "$cmd_all" = 0 ]; then
        echo "go (quick): 改動沒有影響任何 Go 套件，略過 go test"
        return 0
    fi
    if [ "$cores" -gt 4 ] && [ "${#race_pkgs[@]}" -gt 0 ]; then
        local dir rc=0
        dir="$(mktemp -d "${TMPDIR:-/tmp}/am-go-plan.XXXXXX")"
        go_logged "$dir/cmd" go_plan_cmd "$dir" "$cmd_run" "$cmd_all" &
        go_quick_race "$cores" "${race_pkgs[@]}" || rc=1
        wait "$!"
        cat "$dir/cmd.log"
        [ "$(cat "$dir/cmd.rc" 2>/dev/null)" = 0 ] || rc=1
        /bin/rm -rf "$dir"
        return "$rc"
    fi
    if [ "${#race_pkgs[@]}" -gt 0 ]; then go_quick_race "$cores" "${race_pkgs[@]}" || return 1; fi
    go_quick_cmd "$cores" "$cmd_run" "$cmd_all"
}

go_quick_race() {
    local n="$1"
    shift
    step "go (quick): go test -race -p=${n} -parallel=${GO_TEST_PARALLEL}（$# 個套件）"
    go_test_retrying go_test_split gorun env GOMAXPROCS="$n" GOFLAGS="${GOFLAGS:-${RACE_GOFLAGS:-}}" go test -race -timeout "$GO_TEST_TIMEOUT" -p="$n" -parallel="$GO_TEST_PARALLEL" -- "$@"
}

go_quick_cmd() {
    local n="$1"
    if [ -n "$2" ]; then
        step "${GO_CMD_LABEL:-go (quick)}: go test -p=${n} -parallel=${GO_TEST_PARALLEL} ./cmd/agents-managerd-go/（無 -race，符合的測試）"
    elif [ "$3" = 1 ]; then
        step "go (quick): go test -p=${n} -parallel=${GO_TEST_PARALLEL} ./cmd/agents-managerd-go/（無 -race）"
    else
        return 0
    fi
    go_test_retrying go_cmd_split gorun env GOMAXPROCS="$n" go test -timeout "$GO_TEST_TIMEOUT" -p="$n" -parallel="$GO_TEST_PARALLEL" -- "$2"
}

go_plan_cmd() {
    local dir="$1" i rc=0 names sel
    local -a pids=() logs=() failed=()
    if [ "$3" = 1 ]; then
        gorun go test -list '^(Test|Fuzz|Example)' ./cmd/agents-managerd-go/ >"$dir/list" || return 1
        grep -E '^(Test|Fuzz|Example)' "$dir/list" | LC_ALL=C sort -u >"$dir/names" || true
    else
        tr '|' '\n' <<<"$2" | LC_ALL=C sort -u >"$dir/names"
    fi
    local un=""
    if [ "${CHECK_GO_UNCACHED:-0}" != 1 ]; then
        if ! un="$(go_uncached_cmd_tests)"; then export CHECK_GO_UNCACHED=1; un=""; fi
    fi
    names="$(grep -c . "$dir/names" || true)"
    [ "$names" -gt 0 ] || { echo "go-plan: cmd/agents-managerd-go 沒有列出任何測試，拒絕放行" >&2; return 1; }
    step "go (plan): go test ./cmd/agents-managerd-go/（無 -race，${names} 項分 ${RACE_CMD_SHARDS} 片）"
    : >"$dir/union"
    if [ -n "$un" ]; then
        printf '%s\n' "$un" >"$dir/uncached"
        un="$(LC_ALL=C comm -12 "$dir/names" "$dir/uncached")"
        LC_ALL=C comm -23 "$dir/names" "$dir/uncached" >"$dir/rest"
        mv "$dir/rest" "$dir/names"
        names="$(grep -c . "$dir/names" || true)"
    fi
    if [ -n "$un" ]; then
        logs+=("$dir/uncached.log")
        (gorun go test -count=1 -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" -run "^($(paste -sd '|' - <<<"$un"))$" ./cmd/agents-managerd-go/) >"$dir/uncached.log" 2>&1 &
        pids+=("$!")
    fi
    for ((i = 0; i < RACE_CMD_SHARDS; i++)); do
        sel="$(race_shard_names "$dir/names" "$i" "$RACE_CMD_SHARDS")"
        [ -n "$sel" ] || continue
        printf '%s\n' "$sel" >>"$dir/union"
        logs+=("$dir/shard$i.log")
        (gorun go_cached go test $(go_count_flag) -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" -run "^($(paste -sd '|' - <<<"$sel"))$" ./cmd/agents-managerd-go/) >"$dir/shard$i.log" 2>&1 &
        pids+=("$!")
    done
    for i in "${!pids[@]}"; do
        wait "${pids[$i]}" || failed+=("${logs[$i]}")
    done
    cat "${logs[@]}"
    if declare -F go_note_results >/dev/null 2>&1; then go_note_results "${logs[@]}"; fi
    if ! LC_ALL=C sort "$dir/union" | cmp -s - "$dir/names"; then
        echo "go-plan: ${RACE_CMD_SHARDS} 片合起來不等於計畫的測試，拒絕放行" >&2
        return 1
    fi
    [ "${#failed[@]}" -eq 0 ] || preserve_failed_shard_logs "${failed[@]}"
    [ "${#failed[@]}" -eq 0 ] || go_retry_failed "${failed[@]}" || { rc=1; go_note_red "${failed[@]}"; }
    return "$rc"
}

check_go_plan() {
    local plan
    plan="$(cat "${1:-}" 2>/dev/null || true)"
    if ! grep -q '^RACE ' <<<"$plan" || ! grep -qE '^CMD_(ALL$|RUN .)' <<<"$plan" ||
        grep -qvE '^(RACE [^ ]+|CMD_ALL|CMD_RUN [A-Za-z0-9_|]+)$' <<<"$plan"; then
        echo "go-plan: 計畫不完整（${1:-沒有給檔案}），改跑全部套件" >&2
        check_go strict
        return
    fi
    check_go_quick "" "$plan" "${CHECK_GO_PLAN_CORES:-8}"
}

quick_is_tiny() {
    local plan="$1" parts="$2"
    ! grep -qx -e ops -e web <<<"$parts" && ! grep -q '^CMD_' <<<"$plan" &&
        [ "$(grep -c '^RACE ' <<<"$plan" || true)" -le 3 ]
}

check_quick() {
    local base="${1:-origin/main}" committed dirty untracked files parts go_plan="" fb="" tiny_plan=""
    if ! committed="$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.renames GIT_CONFIG_VALUE_0=false git diff --name-only "${base}...HEAD")"; then
        echo "quick: 無法比較 ${base}...HEAD（${base} 不存在、沒 fetch 或沒有共同祖先？）：看不出改了什麼，拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    if ! dirty="$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.renames GIT_CONFIG_VALUE_0=false git diff --name-only HEAD)"; then
        echo "quick: 無法列出工作樹的改動（git diff --name-only HEAD 失敗）：拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    if ! untracked="$(git ls-files --others --exclude-standard)"; then
        echo "quick: 無法列出未追蹤的檔案（git ls-files 失敗）：拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    files="$(printf '%s\n%s\n%s\n' "$committed" "$dirty" "$untracked" | sort -u)"
    parts="$(printf '%s\n' "$files" | bash scripts/ci-changed-parts.sh)"
    if [ -z "$parts" ]; then
        echo "quick: 只有文件類改動，不用跑"
        unset CHECK_MAX_LOAD
        return 0
    fi
    if grep -qx full <<<"$parts"; then
        echo "quick: 改動觸及 full，退回 changed 檢查"
        check_changed "$base"
        return
    fi
    if grep -qx go <<<"$parts"; then
        go_plan="$(printf '%s\n' "$files" | bash "$ROOT/scripts/check-go-quick.sh")"
        case "$go_plan" in
            FALLBACK\ *)
                fb="${go_plan#FALLBACK }"
                echo "quick: 改動觸及 ${fb}，退回 changed 檢查"
                check_changed "$base"
                return
                ;;
        esac
        tiny_plan="$go_plan"
        go_plan="$(go_add_guards <<<"$go_plan")" || return 1
    fi
    echo "quick（base ${base}）：$(echo "$parts" | tr '\n' ' ')"
    if declare -F check_queue_acquire_quick >/dev/null 2>&1; then
        stats_timed STATS_QUEUE check_queue_acquire_quick || return $?
    fi
    if quick_is_tiny "$tiny_plan" "$parts"; then
        echo "quick: 小型改動（改動本身沒有 cmd、最多 3 個套件、沒有 web／ops；固定守門不計），不等負載閘"
        unset CHECK_MAX_LOAD
    else
        load_gate
    fi
    if grep -qx ob <<<"$parts"; then check_ob; fi
    if grep -qx go <<<"$parts"; then check_go_quick "$files" "$go_plan"; fi
    if grep -qx ops <<<"$parts"; then check_ops "$files"; fi
    if grep -qx web <<<"$parts"; then CHECK_WEB_SHARDS="${CHECK_WEB_SHARDS:-4}" check_web; fi
}

check_changed() {
    local base="${1:-origin/main}" committed dirty untracked files parts
    if ! committed="$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.renames GIT_CONFIG_VALUE_0=false git diff --name-only "${base}...HEAD")"; then
        echo "changed: 無法比較 ${base}...HEAD（${base} 不存在、沒 fetch 或沒有共同祖先？）：看不出改了什麼，拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    if ! dirty="$(GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=diff.renames GIT_CONFIG_VALUE_0=false git diff --name-only HEAD)"; then
        echo "changed: 無法列出工作樹的改動（git diff --name-only HEAD 失敗）：拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    if ! untracked="$(git ls-files --others --exclude-standard)"; then
        echo "changed: 無法列出未追蹤的檔案（git ls-files 失敗）：拒絕放行" >&2
        unset CHECK_MAX_LOAD
        return 2
    fi
    files="$(printf '%s\n%s\n%s\n' "$committed" "$dirty" "$untracked" | sort -u)"
    parts="$(printf '%s\n' "$files" | bash scripts/ci-changed-parts.sh)"
    if [ -z "$parts" ]; then
        echo "changed: 只有文件類改動，不用跑"
        unset CHECK_MAX_LOAD
        return 0
    fi
    local guards=""
    if grep -qx -e go -e full <<<"$parts"; then
        guards="$(go_add_guards </dev/null)" || return 1
    fi
    echo "changed（base ${base}）：$(echo "$parts" | tr '\n' ' ')"
    if declare -F check_queue_acquire_heavy >/dev/null 2>&1; then
        stats_timed STATS_QUEUE check_queue_acquire_heavy || return $?
    fi
    load_gate
    if grep -qx full <<<"$parts"; then
        check_ob; check_ops; check_web; check_go lenient
        return
    fi
    if grep -qx ob <<<"$parts"; then check_ob; fi
    if grep -qx go <<<"$parts"; then check_go strict "$files" "$guards"; fi
    if grep -qx ops <<<"$parts"; then check_ops "$files"; fi
    if grep -qx web <<<"$parts"; then check_web; fi
}

case "${1:-default}" in
    changed) check_changed "${2:-origin/main}" ;;
    quick) check_quick "${2:-origin/main}" ;;
    web) check_web ;;
    web-bundle) check_web_bundle ;;
    web-verify) check_web_verify ;;
    ob) check_ob ;;
    ops)
        if [ -n "${2:-}" ] && [ -n "${3:-}" ]; then
            if ops_files="$(
                git -c core.quotePath=false diff --no-renames --name-only "$2" "$3" &&
                    if [ -n "${4:-}" ]; then git -c core.quotePath=false diff --no-renames --name-only "$2" "$4"; fi
            )"; then
                check_ops "$ops_files"
            else
                echo "ops: 無法比較基準，改跑完整測試" >&2
                check_ops
            fi
        else
            check_ops
        fi
        ;;
    go) check_go "${2:-strict}" "${3:-}" ;;
    go-plan) check_go_plan "${2:-}" ;;
    default) check_ob; check_ops; check_web; check_go lenient ;;
    all)
        check_ob
        check_ops
        check_web
        check_go lenient
        ;;
    *)
        cat >&2 <<'USAGE'
用法：scripts/check.sh [模式]
  changed [base]                 只驗相對 base（預設 origin/main）改到的部分
  quick [base]                   輕量版（Go 只測改動與直接 import 者 -race、cmd 無 -race、最多 4 核；核心路徑退回 changed）
  web                            web：install、typecheck、oxlint、bun test、vite build
  web-bundle                     只跑 web 的 install 與 vite build
  web-verify                     只跑 web 的 typecheck、oxlint、bun test（不 install、不 build）
  ob                             OB 腳本測試
  ops [<base> <main> [<head>]]   ops 腳本測試；給了 ref 就只跑那段差異碰到的
  go [strict|lenient] [檔案清單] Go：gofmt、vet、staticcheck、exhaustive、三平台 build、go test -race
  go-plan <計畫檔>               Go：靜態檢查照舊全樹，go test 只跑計畫（scripts/check-go-ci-plan.sh）列的套件
  default                        不帶模式時：ob、ops、web、go lenient
  all                            同 default
USAGE
        exit 2
        ;;
esac
