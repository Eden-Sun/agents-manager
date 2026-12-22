race_step() { printf '\n==> %s\n' "$*"; }

RACE_GOFLAGS="'-gcflags=modernc.org/...=-race=false -d=checkptr=0' -gcflags=modernc.org/sqlite="

RACE_WEIGHTS_FILE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/race-weights.tsv"
RACE_DEFAULT_TEST_WEIGHT=0.2
RACE_CMD_SHARDS=5
RACE_PKG_JOBS=16

race_pkg_flags() {
    local cores="${AM_TEST_RACE_CORES:-$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 1)}"
    if [ "$cores" -ge "$RACE_PKG_JOBS" ]; then echo "-p=$RACE_PKG_JOBS"; fi
}

race_shard_names() {
    awk -v file="$RACE_WEIGHTS_FILE" -v dflt="$RACE_DEFAULT_TEST_WEIGHT" '
        BEGIN { while ((getline line < file) > 0) { split(line, f, " "); if (f[1] == "test") w[f[3]] = f[2] + 0 } }
        { printf "%.3f %s\n", ($0 in w) ? w[$0] : dflt, $0 }' "$1" |
        LC_ALL=C sort -k1,1nr -k2,2 |
        awk -v s="$2" -v n="$3" '{ best = 0; for (i = 1; i < n; i++) if (load[i] + 0 < load[best] + 0) best = i; load[best] += $1; if (best == s) print $2 }'
}

race_order_packages() {
    awk -v file="$RACE_WEIGHTS_FILE" -v prefix="$1/" '
        BEGIN { while ((getline line < file) > 0) { split(line, f, " "); if (f[1] == "pkg") w[prefix f[3]] = f[2] + 0 } }
        { printf "%.3f %d %s\n", ($0 in w) ? w[$0] : 0, NR, $0 }' |
        LC_ALL=C sort -k1,1nr -k2,2n |
        awk '{ print $3 }'
}

run_go_race_tests() {
    local main_pkg="" has_main=0 t s sel pattern count tmpdir names sorted listed
    local -x GOFLAGS="${GOFLAGS:-$RACE_GOFLAGS}"
    local -a others=() pids=() labels=() logs=()
    for t in "$@"; do
        case "$t" in
            ./...) has_main=1 ;;
            *cmd/agents-managerd-go | *cmd/agents-managerd-go/) has_main=1 ;;
            *) others+=("$t") ;;
        esac
    done
    if [ "$has_main" = 0 ]; then
        gorun go test -race -count=1 -timeout 20m "$@"
        return $?
    fi
    main_pkg="$(gorun go list ./cmd/agents-managerd-go/ 2>/dev/null | tail -n 1)"
    [ -n "$main_pkg" ] || main_pkg="github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go"
    for t in "$@"; do
        if [ "$t" = "./..." ]; then
            if ! listed="$(gorun go list ./... 2>/dev/null)"; then
                echo "go: go list ./... 失敗，無法拆出 cmd/agents-managerd-go 之外的套件" >&2
                return 1
            fi
            others=()
            while IFS= read -r t; do
                if [ -n "$t" ] && [ "$t" != "$main_pkg" ]; then others+=("$t"); fi
            done <<<"$listed"
        fi
    done
    tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/am-race-shards.XXXXXX")"
    names="$tmpdir/names"
    sorted="$tmpdir/sorted"
    list_rc=0
    gorun go test -list '^(Test|Fuzz|Example)' ./cmd/agents-managerd-go/ >"$names" 2>"$tmpdir/list.err" || list_rc=$?
    if [ "$list_rc" != 0 ]; then
        cat "$tmpdir/list.err" >&2
        if [ "$list_rc" = 76 ]; then
            echo "go: go 包裝回 76：等不到本機沙箱名額（負載／記憶體／磁碟不足或等待逾時，AGM_GO_LOCAL_WAIT），不是測試失敗；負載降下後重跑" >&2
        fi
        echo "go: go test -list 列不出 cmd/agents-managerd-go 的測試（rc=${list_rc}），拒絕放行" >&2
        /bin/rm -rf "$tmpdir"
        return 1
    fi
    grep -E '^(Test|Fuzz|Example)' "$names" | LC_ALL=C sort >"$sorted" || true
    if [ ! -s "$sorted" ]; then
        echo "go: cmd/agents-managerd-go 的測試清單是空的（go test -list），拒絕放行" >&2
        /bin/rm -rf "$tmpdir"
        return 1
    fi
    local total
    total="$(wc -l <"$sorted" | tr -d ' ')"
    local -a sels=()
    : >"$tmpdir/union"
    for ((s = 0; s < RACE_CMD_SHARDS; s++)); do
        sels[$s]="$(race_shard_names "$sorted" "$s" "$RACE_CMD_SHARDS")"
        if [ -n "${sels[$s]}" ]; then printf '%s\n' "${sels[$s]}" >>"$tmpdir/union"; fi
    done
    if ! LC_ALL=C sort "$tmpdir/union" | cmp -s - "$sorted" || [ -n "$(LC_ALL=C sort "$tmpdir/union" | uniq -d)" ]; then
        echo "go: cmd/agents-managerd-go 的 ${RACE_CMD_SHARDS} 片合起來不等於 go test -list 的清單（有漏或重複），拒絕放行" >&2
        /bin/rm -rf "$tmpdir"
        return 1
    fi
    if [ "${#others[@]}" -gt 1 ]; then
        printf '%s\n' "${others[@]}" >"$tmpdir/pkgs"
        race_order_packages "${main_pkg%/cmd/agents-managerd-go}" <"$tmpdir/pkgs" >"$tmpdir/ordered" || true
        if [ "$(LC_ALL=C sort "$tmpdir/ordered")" = "$(LC_ALL=C sort "$tmpdir/pkgs")" ]; then
            others=()
            while IFS= read -r t; do others+=("$t"); done <"$tmpdir/ordered"
        else
            echo "go: 套件排序失敗，照原順序跑" >&2
        fi
    fi
    race_step "go: go test -race -count=1 -timeout 20m：cmd/agents-managerd-go 分 ${RACE_CMD_SHARDS} 片（共 ${total} 項）與其餘套件並行"
    if [ "${#others[@]}" -gt 0 ]; then
        logs+=("$tmpdir/others.log")
        labels+=("其餘套件")
        (gorun go test -race -count=1 -timeout 20m $(race_pkg_flags) "${others[@]}") >"$tmpdir/others.log" 2>&1 &
        pids+=("$!")
    fi
    for ((s = 0; s < RACE_CMD_SHARDS; s++)); do
        sel="${sels[$s]}"
        count="$(printf '%s\n' "$sel" | grep -c . || true)"
        race_step "go: cmd/agents-managerd-go shard ${s}/${RACE_CMD_SHARDS}：${count} 項"
        if [ "$count" = 0 ]; then continue; fi
        pattern="$(printf '%s\n' "$sel" | paste -sd '|' -)"
        logs+=("$tmpdir/shard${s}.log")
        labels+=("cmd/agents-managerd-go shard ${s}/${RACE_CMD_SHARDS}")
        (gorun go test -race -count=1 -timeout 20m -run "^(${pattern})$" ./cmd/agents-managerd-go/) >"$tmpdir/shard${s}.log" 2>&1 &
        pids+=("$!")
    done
    local i rc=0
    local -a failed=()
    for i in "${!pids[@]}"; do
        if ! wait "${pids[$i]}"; then
            failed+=("${labels[$i]}")
            rc=1
        fi
    done
    for i in "${!pids[@]}"; do
        race_step "go: ${labels[$i]} 輸出"
        cat "${logs[$i]}"
        if grep -q 'test timed out' "${logs[$i]}"; then
            echo "!! ${labels[$i]} 逾時：go test -timeout 20m（每套件／每片上限 20m）" >&2
        fi
    done
    /bin/rm -rf "$tmpdir"
    if [ "$rc" != 0 ]; then
        echo "!! go test -race 失敗：${failed[*]}" >&2
        return 1
    fi
    return 0
}
