#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-queue-test.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0

ok() { printf 'ok   - %s\n' "$1"; }
bad() { printf 'FAIL - %s\n' "$1" >&2; fail=1; }

wait_for_file() {
    local path="$1" i=0
    while [ ! -f "$path" ] && [ "$i" -lt 200 ]; do
        sleep 0.05
        i=$((i + 1))
    done
    [ -f "$path" ]
}

wait_for_grep() {
    local path="$1" pat="$2" i=0
    while [ "$i" -lt 200 ]; do
        if [ -f "$path" ] && grep -qF -- "$pat" "$path" 2>/dev/null; then
            return 0
        fi
        sleep 0.05
        i=$((i + 1))
    done
    return 1
}

run_suite() {
    local mode_label="$1" force_py="$2"
    local qdir="$tmp/q-${mode_label}"
    mkdir -p "$qdir"

    local order_log="$tmp/order-${mode_label}.log"
    local h_ready="$tmp/h-ready-${mode_label}"
    local h_go="$tmp/h-go-${mode_label}"
    : >"$order_log"

    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qdir" CHECK_QUEUE_WHO="holder-a" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        printf 'holder-a\n' >>"$order_log"
        : >"$h_ready"
        while [ ! -f "$h_go" ]; do sleep 0.05; done
    ) >"$tmp/holder-${mode_label}.out" 2>&1 &
    local hpid=$!

    wait_for_file "$h_ready" || true

    local w_pids=()
    local pos=1 pos_ok=1 w
    for w in w1 w2 w3; do
        (
            . "$ROOT/scripts/check-queue.sh"
            trap check_queue_release EXIT
            CHECK_QUEUE_DIR="$qdir" CHECK_QUEUE_WHO="$w" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=30 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
                check_queue_acquire_heavy
            printf '%s\n' "$w" >>"$order_log"
        ) >"$tmp/${w}-${mode_label}.out" 2>&1 &
        w_pids+=("$!")
        if ! wait_for_grep "$tmp/${w}-${mode_label}.out" "排隊第 ${pos} 位（目前執行：holder-a"; then
            pos_ok=0
        fi
        pos=$((pos + 1))
    done

    : >"$h_go"
    wait "$hpid" || true
    for wp in "${w_pids[@]}"; do wait "$wp" || true; done

    local got_order
    got_order="$(paste -sd ',' "$order_log")"
    if [ "$got_order" = "holder-a,w1,w2,w3" ]; then
        ok "${mode_label}: strict FIFO ticket order (${got_order})"
    else
        bad "${mode_label}: expected holder-a,w1,w2,w3, got ${got_order}"
    fi

    if [ "$pos_ok" = 1 ]; then
        ok "${mode_label}: waiters print queue position and current holder"
    else
        bad "${mode_label}: missing position/holder output: w1=$(cat "$tmp/w1-${mode_label}.out") w2=$(cat "$tmp/w2-${mode_label}.out") w3=$(cat "$tmp/w3-${mode_label}.out")"
    fi

    local qkill="$tmp/qkill-${mode_label}"
    mkdir -p "$qkill"
    local k_ready="$tmp/k-ready-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        CHECK_QUEUE_DIR="$qkill" CHECK_QUEUE_WHO="doomed-holder" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$k_ready"
        exec sleep 30
    ) >/dev/null 2>&1 &
    local doomed_pid=$!
    wait_for_file "$k_ready" || true

    local next_ok="$tmp/next-ok-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qkill" CHECK_QUEUE_WHO="survivor" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=15 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$next_ok"
    ) >"$tmp/survivor-${mode_label}.out" 2>&1 &
    local surv_pid=$!
    wait_for_grep "$tmp/survivor-${mode_label}.out" "排隊第 1 位（目前執行：doomed-holder" || true
    kill -9 "$doomed_pid" 2>/dev/null || true
    wait "$doomed_pid" 2>/dev/null || true
    local surv_rc=0
    wait "$surv_pid" || surv_rc=$?
    if [ "$surv_rc" = 0 ] && [ -f "$next_ok" ]; then
        ok "${mode_label}: kill -9 on holder automatically frees lock for next waiter"
    else
        bad "${mode_label}: survivor failed after holder kill -9 (rc=${surv_rc}): $(cat "$tmp/survivor-${mode_label}.out")"
    fi

    local qdeadw="$tmp/qdeadw-${mode_label}"
    mkdir -p "$qdeadw"
    local dw_ready="$tmp/dw-ready-${mode_label}"
    local dw_go="$tmp/dw-go-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qdeadw" CHECK_QUEUE_WHO="h-dw" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$dw_ready"
        while [ ! -f "$dw_go" ]; do sleep 0.05; done
    ) >/dev/null 2>&1 &
    local hdw_pid=$!
    wait_for_file "$dw_ready" || true

    (
        . "$ROOT/scripts/check-queue.sh"
        CHECK_QUEUE_DIR="$qdeadw" CHECK_QUEUE_WHO="dead-waiter" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=15 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
    ) >"$tmp/deadw-${mode_label}.out" 2>&1 &
    local deadw_pid=$!
    wait_for_grep "$tmp/deadw-${mode_label}.out" "排隊第 1 位（目前執行：h-dw" || true

    local behind_ok="$tmp/behind-ok-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qdeadw" CHECK_QUEUE_WHO="behind-waiter" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=15 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$behind_ok"
    ) >"$tmp/behind-${mode_label}.out" 2>&1 &
    local behind_pid=$!
    wait_for_grep "$tmp/behind-${mode_label}.out" "排隊第 2 位（目前執行：h-dw" || true

    kill -9 "$deadw_pid" 2>/dev/null || true
    wait "$deadw_pid" 2>/dev/null || true
    : >"$dw_go"
    wait "$hdw_pid" 2>/dev/null || true
    local behind_rc=0
    wait "$behind_pid" || behind_rc=$?
    if [ "$behind_rc" = 0 ] && [ -f "$behind_ok" ]; then
        ok "${mode_label}: kill -9 on waiter #1 does not block waiter #2"
    else
        bad "${mode_label}: waiter #2 stuck after waiter #1 killed (rc=${behind_rc})"
    fi

    local qto="$tmp/qto-${mode_label}"
    mkdir -p "$qto"
    local to_ready="$tmp/to-ready-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qto" CHECK_QUEUE_WHO="long-runner" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$to_ready"
        exec sleep 15
    ) >/dev/null 2>&1 &
    local to_hpid=$!
    wait_for_file "$to_ready" || true

    local to_rc=0
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qto" CHECK_QUEUE_WHO="impatient" CHECK_QUEUE_INTERVAL=0.1 CHECK_QUEUE_TIMEOUT=1 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
    ) >"$tmp/to-${mode_label}.out" 2>&1 || to_rc=$?
    kill -9 "$to_hpid" 2>/dev/null || true
    wait "$to_hpid" 2>/dev/null || true
    if [ "$to_rc" = 124 ] && grep -q '排隊逾時' "$tmp/to-${mode_label}.out" && grep -q 'long-runner' "$tmp/to-${mode_label}.out"; then
        ok "${mode_label}: timeout exits 124 with clear message"
    else
        bad "${mode_label}: timeout unexpected (rc=${to_rc}): $(cat "$tmp/to-${mode_label}.out")"
    fi

    local qq="$tmp/qq-${mode_label}"
    mkdir -p "$qq"
    local qh_ready="$tmp/qh-ready-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qq" CHECK_QUEUE_WHO="heavy-holder" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_heavy
        : >"$qh_ready"
        exec sleep 20
    ) >/dev/null 2>&1 &
    local qh_pid=$!
    wait_for_file "$qh_ready" || true

    local q_pids=()
    local s
    for s in 1 2 3; do
        (
            . "$ROOT/scripts/check-queue.sh"
            trap check_queue_release EXIT
            CHECK_QUEUE_DIR="$qq" CHECK_QUEUE_WHO="q${s}" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=15 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
                check_queue_acquire_quick
            : >"$tmp/q${s}-got-${mode_label}"
            exec sleep 20
        ) >/dev/null 2>&1 &
        q_pids+=("$!")
    done

    local q123_ok=1
    for s in 1 2 3; do
        wait_for_file "$tmp/q${s}-got-${mode_label}" || q123_ok=0
    done

    if [ "$q123_ok" = 1 ]; then
        ok "${mode_label}: 3 quick slots run concurrently while heavy queue is held"
    else
        bad "${mode_label}: 3 quick slots did not all acquire while heavy held"
    fi

    local q4_got="$tmp/q4-got-${mode_label}"
    (
        . "$ROOT/scripts/check-queue.sh"
        trap check_queue_release EXIT
        CHECK_QUEUE_DIR="$qq" CHECK_QUEUE_WHO="q4" CHECK_QUEUE_INTERVAL=0.05 CHECK_QUEUE_TIMEOUT=15 CHECK_QUEUE_FORCE_PY_FLOCK="$force_py" \
            check_queue_acquire_quick
        : >"$q4_got"
    ) >"$tmp/q4-${mode_label}.out" 2>&1 &
    local q4_pid=$!
    if wait_for_grep "$tmp/q4-${mode_label}.out" "quick 名額已滿（3/3）" && [ ! -f "$q4_got" ]; then
        ok "${mode_label}: 4th quick waits while 3 slots are full"
    else
        bad "${mode_label}: 4th quick should wait: got=$(ls "$q4_got" 2>/dev/null || echo no) out=$(cat "$tmp/q4-${mode_label}.out")"
    fi

    kill -9 "${q_pids[0]}" 2>/dev/null || true
    wait "${q_pids[0]}" 2>/dev/null || true
    local q4_rc=0
    wait "$q4_pid" || q4_rc=$?
    if [ "$q4_rc" = 0 ] && [ -f "$q4_got" ]; then
        ok "${mode_label}: 4th quick enters immediately after a quick holder is kill -9'd"
    else
        bad "${mode_label}: 4th quick failed after slot freed (rc=${q4_rc}): $(cat "$tmp/q4-${mode_label}.out")"
    fi

    kill -9 "${q_pids[1]}" "${q_pids[2]}" "$qh_pid" 2>/dev/null || true
    wait "${q_pids[1]}" "${q_pids[2]}" "$qh_pid" 2>/dev/null || true
}

run_suite "flock" 0
run_suite "pyflock" 1

exit "$fail"
