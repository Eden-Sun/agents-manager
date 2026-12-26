flake_log="${WEB_FLAKE_LOG:-${XDG_CACHE_HOME:-$HOME/.cache}/agents-manager/web-flakes.tsv}"
flake_days="${WEB_FLAKE_WINDOW_DAYS:-7}"
flake_fail_after="${WEB_FLAKE_FAIL_AFTER:-3}"
flaky=()
flake_note() {
    local column="$1" label="$2" names="$3" now iso name seen
    now="$(date +%s)"
    iso="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    mkdir -p "$(dirname "$flake_log")" 2>/dev/null || return 0
    while IFS= read -r name; do
        printf '%s\t%s\t%s\t%s\n' "$now" "$iso" "$column" "$name" >> "$flake_log" 2>/dev/null || return 0
        seen="$(awk -F '\t' -v since="$((now - flake_days * 86400))" -v name="$name" '$1 >= since && $4 == name { n++ } END { print n + 0 }' "$flake_log" 2>/dev/null)"
        printf '!! flake：%s（%s；近 %s 天第 %s 次，紀錄在 %s）\n' "$name" "$label" "$flake_days" "${seen:-1}" "$flake_log" >&2
        if [ "$flake_fail_after" -gt 0 ] && [ "${seen:-1}" -ge "$flake_fail_after" ]; then flaky+=("$name"); fi
    done <<<"$names"
    if [ "$(wc -l < "$flake_log" 2>/dev/null || echo 0)" -gt 2000 ]; then
        tail -n 1000 "$flake_log" > "$flake_log.tmp" 2>/dev/null && mv "$flake_log.tmp" "$flake_log"
    fi
}
