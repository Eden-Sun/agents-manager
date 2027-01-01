race_step() { printf '\n==> %s\n' "$*"; }

RACE_GOFLAGS="'-gcflags=modernc.org/...=-race=false -d=checkptr=0' -gcflags=modernc.org/sqlite="

RACE_WEIGHTS_FILE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/race-weights.tsv"
RACE_DEFAULT_TEST_WEIGHT=0.2
RACE_CMD_SHARDS=5
RACE_PKG_JOBS=16
GO_TEST_PARALLEL=8
GO_SCRIPTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GO_UNCACHED_FILE="$GO_SCRIPTS_DIR/go-uncached.txt"
GO_CMD_PKG=cmd/agents-managerd-go
GO_SALT_FILE="${AM_GO_SALT_FILE:-${HOME:-/nonexistent}/.cache/agents-manager/go-local/test-salt}"
GO_TEST_TIMEOUT=20m
GO_CACHE_PREPARED=0
GO_MIRROR=""
GO_FAIL_FLAG=""
GO_OFF_REASON=""

GO_RETRY_MAX=5
if [ -f "$(dirname "${BASH_SOURCE[0]}")/flake-record.sh" ]; then
    . "$(dirname "${BASH_SOURCE[0]}")/flake-record.sh"
fi

go_failed_tests() {
    awk '
        /^--- FAIL: / { pending[++n] = $3; next }
        $1 == "FAIL" && NF >= 2 { if (n == 0) bad = 1; for (i = 1; i <= n; i++) print $2, pending[i]; n = 0; packages++; next }
        $1 == "ok" && NF >= 2 && n > 0 { bad = 1 }
        END { exit (bad || n > 0 || packages == 0) ? 1 : 0 }' "$1"
}

go_retry_refused() {
    printf '!! go 不重試：%s\n' "$1" >&2
    return 1
}

preserve_failed_shard_logs() {
    local keepdir="${AM_FAILED_SHARD_DIR:-${TMPDIR:-/tmp}/am-failed-shards}"
    local stamp log base dest
    stamp="$(date +%Y%m%d-%H%M%S)"
    mkdir -p "$keepdir" 2>/dev/null || return 0
    for log in "$@"; do
        [ -f "$log" ] || continue
        base="$(basename "$log" .log)"
        dest="$keepdir/${stamp}-${base}.log"
        cp "$log" "$dest" 2>/dev/null || continue
        printf '\n!! 失敗分片的 log 已保留：%s\n' "$dest"
    done
}

go_retry_failed() {
    local log found plan="" hit total pkg names name pattern out place group
    declare -F flake_note >/dev/null 2>&1 || return 1
    for log in "$@"; do
        hit="$(grep -m1 -E 'WARNING: DATA RACE|^panic:|^fatal error:|test timed out after|\[build failed\]|\[setup failed\]|^signal: ' "$log")" &&
            { go_retry_refused "$hit"; return 1; }
        found="$(go_failed_tests "$log")" || { go_retry_refused "紅的原因不只是具名的測試失敗"; return 1; }
        plan+="$found"$'\n'
    done
    plan="$(printf '%s' "$plan" | grep . | LC_ALL=C sort -u)"
    total="$(printf '%s\n' "$plan" | grep -c .)"
    if [ "$total" = 0 ] || [ "$total" -gt "$GO_RETRY_MAX" ]; then
        go_retry_refused "失敗的測試有 ${total} 條（只重試 1 到 ${GO_RETRY_MAX} 條）"
        return 1
    fi
    flaky=()
    out="$(mktemp "${TMPDIR:-/tmp}/am-go-retry.XXXXXX")"
    plan="$(while read -r pkg name; do
        if [ -z "${GO_MIRROR:-}" ] || go_uncached_test "$pkg" "$name"; then place=real; else place=hidden; fi
        printf '%s %s %s\n' "$place" "$pkg" "$name"
    done <<<"$plan" | LC_ALL=C sort)"
    for group in $(printf '%s\n' "$plan" | awk '{ print $1 ":" $2 }' | uniq); do
        pkg="${group#*:}"
        names="$(printf '%s\n' "$plan" | awk -v place="${group%%:*}" -v pkg="$pkg" '$1 == place && $2 == pkg { print $3 }')"
        pattern="$(printf '%s\n' "$names" | paste -sd '|' -)"
        printf '\n==> go 重試（單獨跑一次，-race）：%s %s\n' "$pkg" "$(printf '%s' "$names" | tr '\n' ' ')" >&2
        local -a where=()
        if [ "${group%%:*}" = hidden ]; then where=(go_cached); fi
        if ! gorun ${where[@]+"${where[@]}"} env GOFLAGS="${GOFLAGS:-$RACE_GOFLAGS}" go test -race -count=1 -timeout 20m -v -run "^(${pattern})$" "$pkg" >"$out" 2>&1; then
            cat "$out"
            /bin/rm -f "$out"
            go_retry_refused "單獨重跑仍紅：$pkg"
            return 1
        fi
        for name in $names; do
            if ! grep -q "^--- PASS: ${name} " "$out"; then
                cat "$out"
                /bin/rm -f "$out"
                go_retry_refused "重跑沒有看到 ${name} 的 PASS"
                return 1
            fi
        done
        flake_note go "go，單獨重跑綠" "$(printf '%s\n' "$names" | sed "s|^|${pkg}.|")"
    done
    /bin/rm -f "$out"
    if [ "${#flaky[@]}" -gt 0 ]; then
        printf '!! 同一條測試近 %s 天已 flake 滿 %s 次，不再當成綠燈：%s\n' "$flake_days" "$flake_fail_after" "${flaky[*]}" >&2
        return 1
    fi
    printf '!! go：%s 條平行跑時紅、單獨重跑綠的測試仍算綠（見上面的 flake 紀錄）\n' "$total" >&2
}

go_test_retrying() {
    local log rc=0
    log="$(mktemp "${TMPDIR:-/tmp}/am-go-test.XXXXXX")"
    "$@" 2>&1 | tee "$log" && rc=0 || rc=${PIPESTATUS[0]}
    go_note_results "$log"
    if [ "$rc" != 0 ] && go_retry_failed "$log"; then rc=0; fi
    if [ "$rc" != 0 ]; then go_note_red "$log"; fi
    /bin/rm -f "$log"
    return "$rc"
}

go_uncached_list_valid() {
    local line dir file extra n=0
    [ -r "$GO_UNCACHED_FILE" ] || return 1
    while read -r line || [ -n "$line" ]; do
        [ -n "$line" ] || continue
        read -r dir file extra <<<"$line"
        [ -z "$extra" ] && [ "$dir $file" != "$GO_CMD_PKG " ] && compgen -G "$GO_SCRIPTS_DIR/../godaemon/$dir/*.go" >/dev/null || return 1
        if [ -n "$file" ]; then
            case "$file" in *_test.go) ;; *) return 1 ;; esac
            grep -qE '^func (Test|Fuzz|Example)' "$GO_SCRIPTS_DIR/../godaemon/$dir/$file" || return 1
        fi
        n=$((n + 1))
    done <"$GO_UNCACHED_FILE"
    [ "$n" -gt 0 ]
}

go_salt_write() {
    mkdir -p "$(dirname "$GO_SALT_FILE")" && printf '%s\n' "$1" >"$GO_SALT_FILE.$$" && mv -f "$GO_SALT_FILE.$$" "$GO_SALT_FILE"
}

go_salt_read() {
    [ -e "$GO_SALT_FILE" ] || go_salt_write "$((RANDOM % 3599 + 1))" || return 1
    local salt
    salt="$(cat "$GO_SALT_FILE")" || return 1
    case "$salt" in '' | *[!0-9]* | 0* | ?????*) return 1 ;; esac
    echo "$salt"
}

go_salt_bump() {
    local salt
    salt="$(go_salt_read)" || salt=$((RANDOM % 3599))
    go_salt_write "$((salt % 3599 + 1))" ||
        echo "!! go: 寫不下 ${GO_SALT_FILE}：舊的測試快取沒有作廢，請用 CHECK_GO_UNCACHED=1 重跑" >&2
}

go_note_results() {
    if [ -n "${GO_RESULTS_FILE:-}" ]; then grep -hE $'^(ok|FAIL)[ \t]+[^ \t]+[ \t]' "$@" >>"$GO_RESULTS_FILE" || true; fi
}

go_note_red() {
    if [ -n "$GO_FAIL_FLAG" ] && grep -qE $'^(--- FAIL:|panic: |fatal error: |WARNING: DATA RACE|FAIL\t[^\t]+\t[0-9.]+s)' "$@"; then : >"$GO_FAIL_FLAG"; fi
}

go_hiding_available() {
    [ "${AGM_GO_LOCAL:-0}" != 1 ] && command -v bwrap >/dev/null 2>&1 &&
        [ -x "${AGM_GO_SHIM_LOCAL:-${HOME:-/nonexistent}/.config/agents-manager/go-shim-local.sh}" ] &&
        grep -q AGM_GO_SHIM_LOCAL "$(command -v go)"
}

go_mirror() {
    GO_MIRROR="$(mktemp -d "${TMPDIR:-/tmp}/am-go-mirror.XXXXXX")" &&
        (unset GIT_DIR GIT_WORK_TREE && git init -q "$GO_MIRROR") &&
        cp -Rp "$GO_SCRIPTS_DIR/../godaemon" "$GO_MIRROR/godaemon"
}

go_cached() {
    if [ -n "${GO_MIRROR:-}" ]; then (unset GIT_DIR GIT_WORK_TREE && cd "$GO_MIRROR/godaemon" && "$@"); else "$@"; fi
}

go_cache_drop() {
    if [ -n "$GO_MIRROR" ]; then /bin/rm -rf "${GO_MIRROR:?}"; GO_MIRROR=""; fi
}

go_mirror_sweep() {
    local dir
    find "${TMPDIR:-/tmp}/" -mindepth 1 -maxdepth 1 -type d -name 'am-go-mirror.*' -user "$(id -u)" -mtime +0 -print0 2>/dev/null |
        while IFS= read -r -d '' dir; do
            if [ -d "$dir/godaemon" ] && [ -d "$dir/.git" ]; then /bin/rm -rf "${dir:?}" || true; fi
        done || true
}

go_cache_prepare() {
    local salt="" datahash=""
    [ "$GO_CACHE_PREPARED" = 0 ] || return 0
    GO_CACHE_PREPARED=1
    GO_FAIL_FLAG="${TMPDIR:-/tmp}/am-go-red.$$"
    /bin/rm -f "$GO_FAIL_FLAG"
    go_mirror_sweep
    if [ "${CHECK_GO_UNCACHED:-0}" = 1 ]; then
        GO_OFF_REASON="CHECK_GO_UNCACHED=1"
        return 0
    fi
    if ! go_hiding_available; then GO_OFF_REASON="no local sandbox"
    elif ! go_uncached_list_valid; then GO_OFF_REASON="go-uncached.txt is missing or invalid"
    elif ! salt="$(go_salt_read)"; then GO_OFF_REASON="the salt file is invalid"
    elif ! go_mirror; then GO_OFF_REASON="the copy of godaemon failed"
    elif ! datahash="$(python3 -B "$GO_SCRIPTS_DIR/go-test-mtimes.py" "$GO_MIRROR/godaemon")"; then GO_OFF_REASON="go-test-mtimes.py failed"
    else
        GO_TEST_TIMEOUT="1200s${salt}ms${datahash}ns"
        return 0
    fi
    go_cache_drop
    echo "!! go: 這次全部 -count=1 重跑：${GO_OFF_REASON}" >&2
    export CHECK_GO_UNCACHED=1
}

go_cache_finish() {
    local rc="$1"
    go_cache_drop
    if [ -n "$GO_FAIL_FLAG" ] && [ -e "$GO_FAIL_FLAG" ]; then
        /bin/rm -f "$GO_FAIL_FLAG"
        if [ "$rc" != 0 ] && [ "${CHECK_GO_UNCACHED:-0}" = 1 ]; then go_salt_bump; fi
    fi
    GO_CACHE_PREPARED=0
}

go_uncached_test() {
    case "$1" in
        */"$GO_CMD_PKG") go_uncached_cmd_tests | grep -xF "$2" >/dev/null ;;
        *) go_uncached_package "$1" ;;
    esac
}

go_uncached_package() {
    case "$1" in */godaemon/internal/repoguard) return 0 ;; esac
    awk -v pkg="$1" 'NF == 1 { tail = "/godaemon/" $1; if (length(pkg) >= length(tail) && substr(pkg, length(pkg) - length(tail) + 1) == tail) found = 1 } END { exit !found }' "$GO_UNCACHED_FILE"
}

go_uncached_cmd_tests() {
    local file
    for file in $(awk -v pkg="$GO_CMD_PKG" 'NF == 2 && $1 == pkg { print $2 }' "$GO_UNCACHED_FILE"); do
        sed -nE 's/^func ((Test|Fuzz|Example)[A-Za-z0-9_]*)\(.*/\1/p' "$GO_SCRIPTS_DIR/../godaemon/$GO_CMD_PKG/$file"
    done | sed '/^TestMain$/d' | LC_ALL=C sort -u
}

go_test_split() {
    local listed p rc=0
    local -a run=() cached=() uncached=()
    while [ "$1" != -- ]; do run+=("$1"); shift; done
    shift
    if [ "${CHECK_GO_UNCACHED:-0}" = 1 ]; then "${run[@]}" -count=1 "$@"; return; fi
    listed="$(printf '%s\n' "$@")"
    case "$listed" in
        *...* | ./*)
            if ! listed="$(gorun go list "$@")" || [ -z "$listed" ]; then
                "${run[@]}" -count=1 "$@"
                return
            fi
            ;;
    esac
    while IFS= read -r p; do
        if go_uncached_package "$p"; then uncached+=("$p"); else cached+=("$p"); fi
    done <<<"$listed"
    if [ "${#cached[@]}" -gt 0 ]; then "${run[0]}" go_cached "${run[@]:1}" "${cached[@]}" || rc=$?; fi
    if [ "${#uncached[@]}" -gt 0 ]; then "${run[@]}" -count=1 "${uncached[@]}" || rc=$?; fi
    return "$rc"
}

go_cmd_split() {
    local names un keep only rc=0
    local -a run=()
    while [ "$1" != -- ]; do run+=("$1"); shift; done
    names="$(tr '|' '\n' <<<"$2" | sed '/^$/d' | LC_ALL=C sort -u)"
    if [ "${CHECK_GO_UNCACHED:-0}" = 1 ] || ! un="$(go_uncached_cmd_tests)"; then
        if [ -n "$names" ]; then run+=(-run "^($(paste -sd '|' - <<<"$names"))$"); fi
        "${run[@]}" -count=1 "./$GO_CMD_PKG/"
        return
    fi
    if [ -z "$names" ]; then
        if [ -z "$un" ]; then "${run[0]}" go_cached "${run[@]:1}" "./$GO_CMD_PKG/"; return; fi
        un="$(paste -sd '|' - <<<"$un")"
        "${run[0]}" go_cached "${run[@]:1}" -skip "^(${un})$" "./$GO_CMD_PKG/" || rc=$?
        "${run[@]}" -count=1 -run "^(${un})$" "./$GO_CMD_PKG/" || rc=$?
        return "$rc"
    fi
    keep="$(LC_ALL=C comm -23 <(printf '%s\n' "$names") <(printf '%s\n' "$un"))"
    only="$(LC_ALL=C comm -12 <(printf '%s\n' "$names") <(printf '%s\n' "$un"))"
    if [ -n "$keep" ]; then "${run[0]}" go_cached "${run[@]:1}" -run "^($(paste -sd '|' - <<<"$keep"))$" "./$GO_CMD_PKG/" || rc=$?; fi
    if [ -n "$only" ]; then "${run[@]}" -count=1 -run "^($(paste -sd '|' - <<<"$only"))$" "./$GO_CMD_PKG/" || rc=$?; fi
    return "$rc"
}

go_count_flag() {
    if [ "${CHECK_GO_UNCACHED:-0}" = 1 ]; then echo -count=1; fi
}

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
        go_test_retrying go_test_split gorun go test -race -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" -- "$@"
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
    local un=""
    if [ "${CHECK_GO_UNCACHED:-0}" != 1 ]; then
        if ! un="$(go_uncached_cmd_tests)"; then export CHECK_GO_UNCACHED=1; un=""; fi
    fi
    if [ -n "$un" ]; then
        printf '%s\n' "$un" >"$tmpdir/uncached"
        un="$(LC_ALL=C comm -12 "$sorted" "$tmpdir/uncached")"
        LC_ALL=C comm -23 "$sorted" "$tmpdir/uncached" >"$tmpdir/rest"
        mv "$tmpdir/rest" "$sorted"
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
    race_step "go: go test -race -timeout 20m：cmd/agents-managerd-go 分 ${RACE_CMD_SHARDS} 片（共 ${total} 項）與其餘套件並行"
    if [ "${#others[@]}" -gt 0 ]; then
        logs+=("$tmpdir/others.log")
        labels+=("其餘套件")
        (go_test_split gorun go test -race -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" $(race_pkg_flags) -- "${others[@]}") >"$tmpdir/others.log" 2>&1 &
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
        (gorun go_cached go test -race $(go_count_flag) -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" -run "^(${pattern})$" ./cmd/agents-managerd-go/) >"$tmpdir/shard${s}.log" 2>&1 &
        pids+=("$!")
    done
    if [ -n "$un" ]; then
        logs+=("$tmpdir/uncached.log")
        labels+=("cmd/agents-managerd-go 不快取的測試")
        (gorun go test -race -count=1 -timeout "$GO_TEST_TIMEOUT" -parallel="$GO_TEST_PARALLEL" -run "^($(paste -sd '|' - <<<"$un"))$" ./cmd/agents-managerd-go/) >"$tmpdir/uncached.log" 2>&1 &
        pids+=("$!")
    fi
    local i rc=0
    local -a failed=() failed_logs=()
    for i in "${!pids[@]}"; do
        if ! wait "${pids[$i]}"; then
            failed+=("${labels[$i]}")
            failed_logs+=("${logs[$i]}")
            rc=1
        fi
    done
    for i in "${!pids[@]}"; do
        race_step "go: ${labels[$i]} 輸出"
        cat "${logs[$i]}"
        go_note_results "${logs[$i]}"
        if grep -q 'test timed out' "${logs[$i]}"; then
            echo "!! ${labels[$i]} 逾時：go test -timeout 20m（每套件／每片上限 20m）" >&2
        fi
    done
    if [ "$rc" != 0 ]; then preserve_failed_shard_logs "${failed_logs[@]}"; fi
    if [ "$rc" != 0 ] && go_retry_failed "${failed_logs[@]}"; then rc=0; fi
    if [ "$rc" != 0 ]; then go_note_red "${failed_logs[@]}"; fi
    /bin/rm -rf "$tmpdir"
    if [ "$rc" != 0 ]; then
        echo "!! go test -race 失敗：${failed[*]}" >&2
        return 1
    fi
    return 0
}
