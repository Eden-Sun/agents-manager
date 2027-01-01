STATS_MODE=default
STATS_QUEUE=0
STATS_LOAD=0
STATS_PACKAGES=0
STATS_START=$SECONDS
STATS_NESTED="${CHECK_STATS_NESTED:-0}"
export CHECK_STATS_NESTED=1
GO_RESULTS_FILE="$(mktemp "${TMPDIR:-/tmp}/am-go-results.XXXXXX" 2>/dev/null)" || GO_RESULTS_FILE=""

stats_timed() {
    local var="$1" t0=$SECONDS rc=0
    shift
    "$@" || rc=$?
    printf -v "$var" '%s' "$((${!var} + SECONDS - t0))"
    return "$rc"
}

stats_append() {
    local file="${AM_CHECK_STATS_FILE:-${HOME:-/nonexistent}/.cache/agents-manager/check-stats.jsonl}"
    mkdir -p "$(dirname "$file")" || return 1
    printf '%s\n' "$1" >>"$file"
}

stats_finish() {
    local rc="$1" results=0 reused=0 off=false branch line total
    if [ -n "$GO_RESULTS_FILE" ]; then
        results="$(grep -c . "$GO_RESULTS_FILE" || true)"
        reused="$(grep -c '(cached)' "$GO_RESULTS_FILE" || true)"
        /bin/rm -f "$GO_RESULTS_FILE"
    fi
    if [ -n "${GO_OFF_REASON:-}" ]; then
        off=true
        printf 'go: reuse off: %s\n' "$GO_OFF_REASON"
        if [ -n "${AM_CHECK_REUSE_OFF_FILE:-}" ]; then printf '%s\n' "$GO_OFF_REASON" >"$AM_CHECK_REUSE_OFF_FILE" || true; fi
    elif [ "$results" != 0 ]; then
        printf 'go: reused %s of %s package results\n' "$reused" "$results"
    fi
    branch="$(git rev-parse --abbrev-ref HEAD 2>/dev/null | git hash-object --stdin 2>/dev/null | cut -c1-8)" || branch=""
    total=$((SECONDS - STATS_START))
    line="$(printf '{"time":"%s","mode":"%s","branch":"%s","queue_s":%s,"load_s":%s,"run_s":%s,"packages":"%s","reused":%s,"results":%s,"reuse_off":%s,"exit":%s}' \
        "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$STATS_MODE" "$branch" "$STATS_QUEUE" "$STATS_LOAD" "$((total - STATS_QUEUE - STATS_LOAD))" "$STATS_PACKAGES" "$reused" "$results" "$off" "$rc")"
    printf 'check-stats: %s\n' "$line"
    if [ "$STATS_NESTED" != 1 ]; then stats_append "$line" 2>/dev/null || true; fi
}
