#!/usr/bin/env bash
set -euo pipefail

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
CI_ROOT="${AGM_CI_ROOT:-${HOME}/.cache/agents-manager/ci}"
REPO_URL="${AGM_CI_REPO_URL:-git@github.com:Eden-Sun/agents-manager.git}"
GH_REPO="${AGM_CI_GH_REPO:-Eden-Sun/agents-manager}"
CONTEXT="ubuntu-ci"
TIMEOUT="${AGM_CI_TIMEOUT:-45m}"
KILL_AFTER="${AGM_CI_KILL_AFTER:-60s}"
KEEP_LOGS="${AGM_CI_KEEP_LOGS:-30}"
MIN_FREE_GB="${AGM_CI_MIN_FREE_GB:-20}"
OPS_SYNC_INTERVAL="${AGM_CI_OPS_SYNC_INTERVAL:-21600}"
FULL_INTERVAL="${AGM_CI_FULL_INTERVAL:-86400}"
case "${FULL_INTERVAL}" in
    ''|*[!0-9]*)
        echo "ubuntu-ci: AGM_CI_FULL_INTERVAL='${FULL_INTERVAL}' 不是非負整數，改用預設 86400" >&2
        FULL_INTERVAL=86400 ;;
esac
QUIET_AFTER="${AGM_CI_QUIET_AFTER:-1200}"
case "${QUIET_AFTER}" in ''|*[!0-9]*) echo "ubuntu-ci: AGM_CI_QUIET_AFTER='${QUIET_AFTER}' 不是非負整數，改用預設 1200" >&2; QUIET_AFTER=1200 ;; esac
PUSH_POLL="${AGM_CI_PUSH_POLL:-20}"
WEB_BUNDLE_CMD="${AGM_CI_WEB_BUNDLE_CMD:-cd web && bun install --frozen-lockfile && bunx vite build}"
PARTS="ob ops web go"

DEPLOY_DIR="${AGM_CI_DEPLOY_DIR:-${AGM_DIR:-${HOME}/.config/agents-manager/supervisor/AGM}}"
DEPLOY_WAIT="${AGM_CI_DEPLOY_WAIT:-1800}"
DEPLOY_POLL="${AGM_CI_DEPLOY_POLL:-10}"
case "${DEPLOY_WAIT}" in ''|*[!0-9]*) echo "ubuntu-ci: AGM_CI_DEPLOY_WAIT='${DEPLOY_WAIT}' 不是非負整數，改用預設 1800" >&2; DEPLOY_WAIT=1800 ;; esac
case "${DEPLOY_POLL}" in ''|*[!0-9]*|0) DEPLOY_POLL=10 ;; esac
deploy_lock_held() {
    local lock="${DEPLOY_DIR}/daemon-update.lock" pid
    [ -d "${lock}" ] || return 1
    pid=$(cut -d' ' -f1 "${lock}/owner" 2>/dev/null || true)
    case "${pid}" in ''|*[!0-9]*) return 1 ;; esac
    kill -0 "${pid}" 2>/dev/null
}
deploy_building() {
    deploy_lock_held && [ "$(cat "${DEPLOY_DIR}/daemon-update.lock/phase" 2>/dev/null || true)" != swap ]
}
yield_to_deploy() {
    local out="$1" waited=0
    [ "${DEPLOY_WAIT}" -gt 0 ] || return 0
    deploy_building || return 0
    printf '[ubuntu-ci] 部署正在建置（%s/daemon-update.lock），CI 讓路，最多等 %ss\n' "${DEPLOY_DIR}" "${DEPLOY_WAIT}" | tee -a "${out}" >&2
    while deploy_building; do
        if [ "${waited}" -ge "${DEPLOY_WAIT}" ]; then
            printf '[ubuntu-ci] 等了 %ss 部署還沒建完，不再讓路，照跑\n' "${waited}" | tee -a "${out}" >&2
            return 0
        fi
        sleep "${DEPLOY_POLL}"
        waited=$((waited + DEPLOY_POLL))
    done
    printf '[ubuntu-ci] 部署已建完（等了 %ss），開始跑\n' "${waited}" | tee -a "${out}" >&2
}

GIT_BIN="${AGM_CI_GIT_BIN:-git}"
FETCH_TIMEOUT="${AGM_CI_FETCH_TIMEOUT:-300}"
CLONE_TIMEOUT="${AGM_CI_CLONE_TIMEOUT:-600}"
HUNG_AFTER="${AGM_CI_HUNG_AFTER:-11700}"

alert_if_hung() {
    local since now
    since="$(cat "${CI_ROOT}/running-since" 2>/dev/null || true)"
    case "${since}" in *[!0-9]*|'') return 0 ;; esac
    now="$(date +%s)"
    [ $((now - since)) -ge "${HUNG_AFTER}" ] || return 0
    [ -f "${CI_ROOT}/repo/scripts/agm.py" ] || return 0
    timeout -k 5 60 python3 -B "${CI_ROOT}/repo/scripts/agm.py" ops-alert --source ubuntu-ci --reason ci_hung \
        --detail "ubuntu-ci 上一輪從 $(date -u -d "@${since}" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo "${since}") 起還握著鎖（超過 ${HUNG_AFTER} 秒）；CI 與自動部署停擺中。查 systemctl --user status ubuntu-ci.service，必要時 systemctl --user stop ubuntu-ci.service" \
        >/dev/null 2>&1 || true
}

mkdir -p "${CI_ROOT}/logs"
exec 9>"${CI_ROOT}/lock"
if ! flock -n 9; then
    alert_if_hung || true
    exit 0
fi
date +%s > "${CI_ROOT}/running-since" 2>/dev/null || true

if [ ! -d "${CI_ROOT}/repo/.git" ]; then
    timeout -k 10 "${CLONE_TIMEOUT}" "${GIT_BIN}" clone -q "${REPO_URL}" "${CI_ROOT}/repo"
fi
cd "${CI_ROOT}/repo"
timeout -k 10 "${FETCH_TIMEOUT}" "${GIT_BIN}" fetch -q origin main

post_status() {
    local at="$1" state="$2" desc="$3" i
    for i in 1 2 3; do
        if gh api -X POST "repos/${GH_REPO}/statuses/${at}" -f state="${state}" -f context="${CONTEXT}" \
            -f description="${desc}" >/dev/null 2>&1; then
            return 0
        fi
        [ "${i}" -ge 3 ] || sleep "${AGM_CI_STATUS_RETRY_SLEEP:-3}"
    done
    echo "commit status 寫不上去（${state}）" >&2
    return 1
}

retain_unposted_line() {
    if ! printf '%s\n' "$2" >> "$1"; then
        echo "ubuntu-ci: 補送佇列暫存寫失敗，保留原 unposted" >&2
        return 1
    fi
}
defer_unposted_line() {
    if ! retain_unposted_line "$1" "$2"; then
        rm -f -- "$1"
        return 1
    fi
}

post_unposted() {
    local line usha rest ustate udesc retry_file invalid=0
    [ -s "${CI_ROOT}/unposted" ] || return 0
    retry_file="$(mktemp "${CI_ROOT}/unposted.XXXXXX")" || return 1
    while IFS= read -r line || [ -n "${line:-}" ]; do
        [ -n "${line}" ] || continue
        case "${line}" in
            *$'\t'*) usha="${line%%$'\t'*}"; rest="${line#*$'\t'}" ;;
            *) invalid=1; defer_unposted_line "${retry_file}" "${line}" || return 1; continue ;;
        esac
        case "${rest}" in
            *$'\t'*) ustate="${rest%%$'\t'*}"; udesc="${rest#*$'\t'}" ;;
            *) invalid=1; defer_unposted_line "${retry_file}" "${line}" || return 1; continue ;;
        esac
        case "${usha}" in *[!0-9a-f]*|'') invalid=1; defer_unposted_line "${retry_file}" "${line}" || return 1; continue ;; esac
        [ "${#usha}" = 40 ] || { invalid=1; defer_unposted_line "${retry_file}" "${line}" || return 1; continue; }
        case "${ustate}" in pending|success|failure|error) ;; *) invalid=1; defer_unposted_line "${retry_file}" "${line}" || return 1; continue ;; esac
        if ! post_status "${usha}" "${ustate}" "${udesc}"; then
            defer_unposted_line "${retry_file}" "${line}" || return 1
        fi
    done < "${CI_ROOT}/unposted"
    [ "${invalid}" = 0 ] || echo "ubuntu-ci: unposted 有格式錯誤記錄，已保留供檢查（${CI_ROOT}/unposted）" >&2
    if [ -s "${retry_file}" ]; then
        if ! mv -f -- "${retry_file}" "${CI_ROOT}/unposted"; then
            echo "ubuntu-ci: 無法更新補送佇列，保留原 unposted" >&2
            return 1
        fi
    else
        if ! rm -f -- "${retry_file}" "${CI_ROOT}/unposted"; then
            echo "ubuntu-ci: 無法清除已補送的佇列" >&2
            return 1
        fi
    fi
}
post_unposted || true

ops_sync_check() {
    local now last rc=0
    [ "${OPS_SYNC_INTERVAL}" -gt 0 ] 2>/dev/null || return 0
    now="$(date +%s)"
    last="$(cat "${CI_ROOT}/ops-sync.last" 2>/dev/null || echo 0)"
    [ $((now - last)) -ge "${OPS_SYNC_INTERVAL}" ] || return 0
    echo "${now}" > "${CI_ROOT}/ops-sync.last"
    timeout -k 10 120 python3 -B "${CI_ROOT}/repo/scripts/agm.py" ops-sync --check --alert --repo "${CI_ROOT}/repo" \
        > "${CI_ROOT}/ops-sync.json" 2> "${CI_ROOT}/ops-sync.err" || rc=$?
    [ "${rc}" -le 1 ] || echo "ubuntu-ci: ops-sync 檢查沒跑成（rc=${rc}），見 ${CI_ROOT}/ops-sync.err" >&2
    return 0
}
ops_sync_check || true

full_due() {
    local now t f latest=0
    [ "${FULL_INTERVAL}" -gt 0 ] || return 1
    now="$(date +%s)"
    for f in full-success-at full-attempt-at; do
        t="$(cat "${CI_ROOT}/${f}" 2>/dev/null || echo 0)"
        case "${t}" in *[!0-9]*|''|0[0-9]*) t=0 ;; esac
        [ "${#t}" -le 12 ] || t=0
        t=$((10#${t}))
        [ "${t}" -le "${now}" ] || t=0
        [ "${t}" -le "${latest}" ] || latest="${t}"
    done
    if [ "${latest}" = 0 ] && [ -f "${CI_ROOT}/full-success-sha" ]; then
        latest="$(stat -c %Y "${CI_ROOT}/full-success-sha" 2>/dev/null || echo 0)"
        case "${latest}" in *[!0-9]*|''|0[0-9]*) latest=0 ;; esac
        [ "${latest}" -le "${now}" ] || latest=0
    fi
    [ $((now - latest)) -ge "${FULL_INTERVAL}" ]
}

epoch_in() {
    local t now
    now="$(date +%s)"
    t="$(cat "${CI_ROOT}/$1" 2>/dev/null || echo 0)"
    case "${t}" in *[!0-9]*|''|0[0-9]*) t=0 ;; esac
    [ "${#t}" -le 12 ] || t=0
    t=$((10#${t}))
    [ "${t}" -le "${now}" ] || t=0
    echo "${t}"
}
go_uncached=0
if [ "${FULL_INTERVAL}" -gt 0 ] && [ $(($(date +%s) - $(epoch_in uncached-success-at))) -ge "${FULL_INTERVAL}" ]; then go_uncached=1; fi
uncached_full_due() {
    [ "${go_uncached}" = 1 ] && [ $(($(date +%s) - $(epoch_in uncached-attempt-at))) -ge "${FULL_INTERVAL}" ]
}

rm -f -- "${CI_ROOT}/go-reuse-off"
sha="$(git rev-parse origin/main)"
last="$(cat "${CI_ROOT}/last-sha" 2>/dev/null || true)"

is_sha() { case "$1" in *[!0-9a-f]*|'') return 1 ;; esac; [ "${#1}" = 40 ]; }
read_sha_file() { local v; v="$(cat "$1" 2>/dev/null || true)"; is_sha "${v}" || return 1; printf '%s' "${v}"; }
write_sha_file() {
    local tmp
    mkdir -p "$(dirname "$1")" 2>/dev/null || return 1
    tmp="$(mktemp "$1.XXXXXX")" || return 1
    if printf '%s\n' "$2" > "${tmp}" && mv -f -- "${tmp}" "$1"; then return 0; fi
    rm -f -- "${tmp}"
    return 1
}

has_pending_parts() {
    local p
    for p in ${PARTS}; do
        if [ -e "${CI_ROOT}/part-pending/${p}" ] || [ -L "${CI_ROOT}/part-pending/${p}" ]; then return 0; fi
    done
    return 1
}

full_success="$(cat "${CI_ROOT}/full-success-sha" 2>/dev/null || true)"
docs_only_since_full_success() {
    local files parts
    is_sha "${full_success}" || return 1
    git merge-base --is-ancestor "${full_success}" "${sha}" || return 1
    files="$(git -c core.quotePath=false diff --no-renames --name-only "${full_success}" "${sha}")" || return 1
    [ -n "${files}" ] || return 1
    parts="$(printf '%s\n' "${files}" | bash scripts/ci-changed-parts.sh)" || return 1
    [ -z "${parts}" ]
}

head_quiet_for() {
    local seen_sha="" seen_at="" now
    now="$(date +%s)"
    read -r seen_sha seen_at 2>/dev/null < "${CI_ROOT}/head-seen" || true
    case "${seen_at}" in ''|*[!0-9]*|0*) seen_at=$((now + 1)) ;; esac
    if [ "${seen_sha}" != "${sha}" ] || [ "${#seen_at}" -gt 12 ] || [ "${seen_at}" -gt "${now}" ]; then
        printf '%s %s\n' "${sha}" "${now}" > "${CI_ROOT}/head-seen"
        seen_at="${now}"
    fi
    printf '%s' "$((now - seen_at))"
}
quiet_for="$(head_quiet_for)" || quiet_for=0

quiet_full_due() {
    [ "${QUIET_AFTER}" -gt 0 ] && [ "${quiet_for:-0}" -ge "${QUIET_AFTER}" ] || return 1
    [ "${head_green}" = 1 ] && [ "${full_success}" != "${sha}" ] || return 1
    ! docs_only_since_full_success
}

head_green=0
if [ "${sha}" = "${last}" ] && [ "$(cat "${CI_ROOT}/last-state" 2>/dev/null || true)" = "${sha} success" ]; then head_green=1; fi
force_full=0
full_reason=""
if [ "${sha}" = "${last}" ]; then
    if full_due || uncached_full_due; then
        full_reason=periodic
    elif quiet_full_due; then
        full_reason=quiet
    else
        exit 0
    fi
    force_full=1
fi

status() {
    post_status "${sha}" "$1" "$2" || true
}

rewrite_unposted_sha() {
    local target="$1" action="$2" state="${3:-}" desc="${4:-}" line tmp
    if [ "${action}" = remove ] && [ ! -s "${CI_ROOT}/unposted" ]; then
        return 0
    fi
    tmp="$(mktemp "${CI_ROOT}/unposted.XXXXXX")" || return 1
    if [ -s "${CI_ROOT}/unposted" ]; then
        while IFS= read -r line || [ -n "${line:-}" ]; do
            case "${line}" in
                "${target}"$'\t'*) continue ;;
            esac
            if ! printf '%s\n' "${line}" >> "${tmp}"; then
                rm -f -- "${tmp}"
                return 1
            fi
        done < "${CI_ROOT}/unposted"
    fi
    if [ "${action}" = write ] && ! printf '%s\t%s\t%s\n' "${target}" "${state}" "${desc}" >> "${tmp}"; then
        rm -f -- "${tmp}"
        return 1
    fi
    if [ -s "${tmp}" ]; then
        if ! mv -f -- "${tmp}" "${CI_ROOT}/unposted"; then
            rm -f -- "${tmp}"
            return 1
        fi
    elif ! rm -f -- "${tmp}" "${CI_ROOT}/unposted"; then
        return 1
    fi
}

posted_status_ok=0
final_status() {
    posted_status_ok=0
    if post_status "${sha}" "$1" "$2"; then
        posted_status_ok=1
        if ! rewrite_unposted_sha "${sha}" remove; then
            rewrite_unposted_sha "${sha}" write "$1" "$2"
        fi
    else
        rewrite_unposted_sha "${sha}" write "$1" "$2"
    fi
}

kick_update_job() {
    grep -Fqs 'daemon-update.now.json' "${DEPLOY_DIR}/bin/daemon-update-kick.sh" || return 0
    XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}" timeout -k 5 20 "${AGM_CI_SYSTEMCTL_BIN:-systemctl}" \
        --user start --no-block com.agm.daemon-update.service 9>&- >> "${log}" 2>&1 ||
        printf '==> [ubuntu-ci] 叫不起例行更新（不影響 CI 結果，5 分鐘的 timer 會接手）\n' >> "${log}"
}

json_str() {
    local v="$1"
    v="${v//\\/\\\\}"
    v="${v//\"/\\\"}"
    printf '%s' "${v}" | LC_ALL=C tr -d '\000-\037'
}

clip_chars() {
    python3 -X utf8 -c 'import sys; sys.stdout.write(sys.argv[2][:int(sys.argv[1])])' "$1" "$2" 2>/dev/null || printf '%s' "$2"
}

sweep_stale_tmp() {
    local root logical real home_real d
    root="${TMPDIR:-/tmp}"
    case "${root}" in /*) ;; *) return 0 ;; esac
    logical="$(cd "${root}" 2>/dev/null && pwd -L)" || return 0
    real="$(cd "${root}" 2>/dev/null && pwd -P)" || return 0
    [ "${logical}" = "${real}" ] || return 0
    home_real="$(cd "${HOME:-/nonexistent}" 2>/dev/null && pwd -P || true)"
    case "${real}" in /|"${home_real}") return 0 ;; esac
    if [ -n "${home_real}" ]; then
        case "${home_real}" in /) return 0 ;; esac
        case "${real}/" in "${home_real}/"*) return 0 ;; esac
        case "${home_real}/" in "${real}/"*) return 0 ;; esac
    fi
    while IFS= read -r -d '' d; do
        if [ -d "${d}" ] && [ -n "$(find "${d}" -mmin -360 -print -quit 2>/dev/null)" ]; then
            continue
        fi
        rm -rf -- "${d}" 2>/dev/null || true
    done < <(find "${real}" -mindepth 1 -maxdepth 1 \( -type d -o -type f \) -mmin +360 -regextype posix-extended \
        -regex '.*/(am|agm)-[A-Za-z0-9-]*[0-7][0-9A-HJKMNP-TV-Z]{25}(\.[a-z]+)?' -print0 2>/dev/null || true)
}
sweep_stale_tmp || true

free_kb="$(df -Pk "${CI_ROOT}" | awk 'NR==2 {print $4}')"
free_gb=$(( ${free_kb:-0} / 1048576 ))
if [ "${free_gb}" -lt "${MIN_FREE_GB}" ]; then
    if [ "${head_green}" = 1 ]; then
        echo "ubuntu-ci: 磁碟不足（剩 ${free_gb}G，門檻 ${MIN_FREE_GB}G），這輪不補跑整樹 ${sha}" >&2
        exit 0
    fi
    if [ "$(cat "${CI_ROOT}/disk-low-sha" 2>/dev/null || true)" != "${sha}" ]; then
        echo "${sha}" > "${CI_ROOT}/disk-low-sha" 2>/dev/null || true
        status error "磁碟不足，未執行（剩 ${free_gb}G，門檻 ${MIN_FREE_GB}G）"
        printf '{"sha":"%s","state":"error","reason":"disk_low","free_gb":%s,"min_free_gb":%s,"at":"%s"}\n' \
            "${sha}" "${free_gb}" "${MIN_FREE_GB}" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "${CI_ROOT}/status.json" 2>/dev/null || true
    fi
    echo "ubuntu-ci: 磁碟不足（剩 ${free_gb}G，門檻 ${MIN_FREE_GB}G），不跑 ${sha}" >&2
    exit 0
fi
rm -f "${CI_ROOT}/disk-low-sha"

log="${CI_ROOT}/logs/${sha}.log"
started="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
printf '{"sha":"%s","state":"running","started":"%s","log":"%s"}\n' "${sha}" "${started}" "$(json_str "${log}")" > "${CI_ROOT}/status.json"
if [ "${head_green}" = 0 ]; then status pending "ubuntu CI 執行中"; fi

finalized=0
lane_dir=""
flush_lane_log() {
    [ -n "${lane_dir}" ] && [ -f "${lane_dir}/$1.log" ] || return 0
    cat "${lane_dir}/$1.log" >> "${log}"
    rm -f -- "${lane_dir}/$1.log"
}
on_exit() {
    local code=$? p
    if [ -n "${lane_dir}" ]; then
        for p in ${PARTS}; do flush_lane_log "${p}" || true; done
        rm -rf -- "${lane_dir}"
    fi
    if [ "${finalized}" = 0 ]; then
        [ "${head_green}" = 1 ] || status error "ubuntu-ci 腳本中斷（rc=${code}），見 journal"
        printf '{"sha":"%s","state":"error","rc":%s,"started":"%s","log":"%s"}\n' \
            "${sha}" "${code}" "${started}" "$(json_str "${log}")" > "${CI_ROOT}/status.json"
    fi
}
trap on_exit EXIT

kill_jobs() {
    local pid pids
    pids="$(jobs -p)"
    for pid in ${pids}; do kill -TERM "${pid}" 2>/dev/null || true; done
    for pid in ${pids}; do
        wait "${pid}" 2>/dev/null || true
        kill -KILL -- "-${pid}" 2>/dev/null || true
    done
}
stop_jobs() {
    trap '' TERM INT
    kill_jobs
    exit "$1"
}

watch_pid=""
watch_push() {
    timeout -k 5 3h bash -c '
        while sleep "$1"; do
            head="$(timeout -k 5 60 "$2" ls-remote origin refs/heads/main | cut -f1)" || continue
            [ "${#head}" = 40 ] || continue
            if [ "${head}" != "$3" ]; then kill -USR1 "$4"; exit 0; fi
        done' _ "${PUSH_POLL}" "${GIT_BIN}" "${sha}" "$$" 9>&- >> "${log}" 2>&1 &
    watch_pid=$!
}
stop_watch() {
    trap ':' USR1
    [ -n "${watch_pid}" ] || return 0
    kill -TERM "${watch_pid}" 2>/dev/null || true
    wait "${watch_pid}" 2>/dev/null || true
    watch_pid=""
}

part_was_red() {
    local prc=0 psecs
    case ",${failed}," in *",$1,"*) return 0 ;; esac
    if [ -n "${lane_dir}" ]; then
        if read -r prc psecs 2>/dev/null < "${lane_dir}/$1.result"; then
            case "${prc}" in 0|124|137|143) ;; *) return 0 ;; esac
        fi
        grep -Eqs '^--- FAIL: |^test .* \.\.\. FAILED$|^FAIL - ' "${lane_dir}/$1.log" && return 0
    fi
    return 1
}

yield_to_push() {
    local p
    trap ':' TERM INT USR1
    kill_jobs
    for p in ${PARTS}; do
        case " ${pending_before} " in *" ${p} "*) continue ;; esac
        part_was_red "${p}" || rm -f -- "${CI_ROOT}/part-pending/${p}"
    done
    for p in ${PARTS}; do flush_lane_log "${p}" || true; done
    [ -z "${lane_dir}" ] || rm -rf -- "${lane_dir}"
    printf '\n==> [ubuntu-ci] main 有新的 push，整樹測試讓路，之後再補\n' >> "${log}"
    printf '{"sha":"%s","state":"preempted","started":"%s","log":"%s"}\n' \
        "${sha}" "${started}" "$(json_str "${log}")" > "${CI_ROOT}/status.json"
    finalized=1
    trap - EXIT
    exec 9>&-
    exec bash "${SELF}"
}
trap 'stop_jobs 130' INT
trap 'stop_jobs 143' TERM

bounded() {
    local out="$1" pid brc=0
    shift
    timeout -k "${KILL_AFTER}" "${TIMEOUT}" "$@" >> "${out}" 2>&1 9>&- &
    pid=$!
    wait "${pid}" || brc=$?
    case "${brc}" in 124|137|143) kill -KILL -- "-${pid}" 2>/dev/null || true ;; esac
    return "${brc}"
}

run_part() {
    local part="$1" out="$2" prc=0
    local -a clean_env=(env -u AM_MODEL -u AM_EFFORT -u AM_DATA_DIR -u AM_DAEMON_EXE -u AM_CONFIG_PATH)
    if [ "${go_uncached}" = 1 ] && [ "${part}" = go ]; then clean_env+=(CHECK_GO_UNCACHED=1); fi
    if [ "${part}" = go ]; then clean_env+=(AM_CHECK_REUSE_OFF_FILE="${CI_ROOT}/go-reuse-off"); fi
    if [ "${part}" = go ] && [ ! -f web/dist/index.html ]; then
        printf '\n==> [ubuntu-ci] web bundle for go（本輪 HEAD 重建）\n' >> "${out}"
        bounded "${out}" "${clean_env[@]}" bash -c "${WEB_BUNDLE_CMD}" || prc=$?
        [ "${prc}" = 0 ] || return "${prc}"
    fi
    if [ "${part}" = go ] && [ "${go_scope}" = plan ]; then
        bounded "${out}" "${clean_env[@]}" bash scripts/check.sh go-plan "${CI_ROOT}/go-plan" || prc=$?
    else
        bounded "${out}" "${clean_env[@]}" bash scripts/check.sh "${part}" || prc=$?
    fi
    return "${prc}"
}

run_lane() {
    local part prc start
    trap 'stop_jobs 143' TERM
    for part in "$@"; do
        prc=0
        start=${SECONDS}
        run_part "${part}" "${lane_dir}/${part}.log" || prc=$?
        printf '%s %s\n' "${prc}" "$((SECONDS - start))" > "${lane_dir}/${part}.result"
    done
}

git checkout -q --detach -f "${sha}"
git clean -q -fdx -e target -e web/node_modules

mark_pending() {
    if [ "$1" != go ]; then write_sha_file "${CI_ROOT}/part-pending/$1" "${sha}"; return; fi
    if [ "${go_scope}" != plan ]; then rm -f -- "${CI_ROOT}/go-pending-scoped"; fi
    write_sha_file "${CI_ROOT}/part-pending/go" "${sha}"
    if [ "${go_scope}" = plan ]; then write_sha_file "${CI_ROOT}/go-pending-scoped" "${sha}"; fi
}

go_scope=all
go_scope_reason=""
go_packages=null
scope_go() {
    local base plan
    go_scope=all
    if [ -e "${CI_ROOT}/part-pending/go" ] || [ -L "${CI_ROOT}/part-pending/go" ]; then
        [ -e "${CI_ROOT}/go-pending-scoped" ] || { go_scope_reason=all_run_not_green; return 0; }
    fi
    base="$(read_sha_file "${CI_ROOT}/part-success/go")" || { go_scope_reason=no_baseline; return 0; }
    plan="$(env -u AM_MODEL -u AM_EFFORT -u AM_DATA_DIR -u AM_DAEMON_EXE -u AM_CONFIG_PATH \
        timeout -k 10 300 bash scripts/check-go-ci-plan.sh "${base}" "${sha}" 2>"${CI_ROOT}/go-plan.err" 9>&-)" \
        || { go_scope_reason=plan_failed; return 0; }
    case "${plan}" in FALLBACK*) go_scope_reason="$(printf '%s\n' "${plan}" | head -n 1)"; return 0 ;; esac
    if ! grep -q '^RACE ' <<<"${plan}" || ! grep -qE '^CMD_(ALL$|RUN .)' <<<"${plan}" \
        || grep -qvE '^(RACE [^ ]+|CMD_ALL|CMD_RUN [A-Za-z0-9_|]+)$' <<<"${plan}"; then
        go_scope_reason=plan_unreadable
        return 0
    fi
    printf '%s\n' "${plan}" > "${CI_ROOT}/go-plan" || { go_scope_reason=plan_not_saved; return 0; }
    go_scope=plan
    go_scope_reason="${base}"
    go_packages="$(grep -c '^RACE ' <<<"${plan}")"
}

declare -A part_state part_base
run_parts=""
mode=full
select_reason=""
select_full() { mode=full; select_reason="$1"; run_parts="${PARTS}"; }
select_parts() {
    local p cp files out tok
    run_parts=""
    if [ "${force_full}" = 1 ]; then select_full "${full_reason}"; return 0; fi
    read_sha_file "${CI_ROOT}/part-outcomes-v1" >/dev/null || { select_full no_outcome_state; return 0; }
    if ! has_pending_parts && docs_only_since_full_success; then mode=docs_only; select_reason=docs_only; return 0; fi
    is_sha "${full_success}" && git merge-base --is-ancestor "${full_success}" "${sha}" 2>/dev/null \
        || { select_full no_full_baseline; return 0; }
    for p in ${PARTS}; do
        cp="$(read_sha_file "${CI_ROOT}/part-success/${p}")" || { select_full "no_baseline_${p}"; return 0; }
        git merge-base --is-ancestor "${cp}" "${sha}" 2>/dev/null || { select_full "not_ancestor_${p}"; return 0; }
        if [ -e "${CI_ROOT}/part-pending/${p}" ] || [ -L "${CI_ROOT}/part-pending/${p}" ]; then
            run_parts="${run_parts}${run_parts:+ }${p}"
            continue
        fi
        if [ "${cp}" = "${sha}" ]; then part_base[${p}]="${cp}"; continue; fi
        files="$(git -c core.quotePath=false diff --no-renames --name-only "${cp}" "${sha}")" || { select_full diff_failed; return 0; }
        [ -n "${files}" ] || { select_full "empty_diff_${p}"; return 0; }
        out="$(printf '%s\n' "${files}" | bash scripts/ci-changed-parts.sh)" || { select_full classifier_failed; return 0; }
        for tok in ${out}; do
            case " ${PARTS} " in *" ${tok} "*) ;; *) select_full "classifier_${tok}"; return 0 ;; esac
        done
        case " ${out//$'\n'/ } " in
            *" ${p} "*) run_parts="${run_parts}${run_parts:+ }${p}" ;;
            *) part_base[${p}]="${cp}" ;;
        esac
    done
    case " ${run_parts} " in *" go "*) scope_go ;; esac
    if [ "${run_parts}" = "${PARTS}" ] && [ "${go_scope}" != plan ]; then select_full all_parts; return 0; fi
    if [ -n "${run_parts}" ]; then mode=scoped; select_reason=scoped; else mode=reuse; select_reason=reuse; fi
    return 0
}
if ! select_parts; then select_full select_failed; fi
if [ "${mode}" = full ]; then go_scope=all; go_packages=null; fi
docs_only=0
if [ "${mode}" = docs_only ]; then docs_only=1; fi
in_run_parts() { case " ${run_parts} " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

rc=0
failed=""
interrupted=""
signal_only=1
ob_secs=null
ops_secs=null
web_secs=null
go_secs=null
: > "${log}"
printf '==> [ubuntu-ci] mode=%s reason=%s run=[%s]\n' "${mode}" "${select_reason}" "${run_parts}" >> "${log}"
if in_run_parts go; then
    if [ "${go_scope}" = plan ]; then
        printf '==> [ubuntu-ci] go test 只跑計畫：從 %s 起的改動，%s 個套件＋挑出的 cmd 測試\n' "${go_scope_reason}" "${go_packages}" >> "${log}"
    else
        printf '==> [ubuntu-ci] go test 跑全部套件（%s）\n' "${go_scope_reason:-${select_reason}}" >> "${log}"
    fi
fi
pending_before=""
for part in ${PARTS}; do
    if [ -e "${CI_ROOT}/part-pending/${part}" ] || [ -L "${CI_ROOT}/part-pending/${part}" ]; then pending_before="${pending_before} ${part}"; fi
done
if [ "${full_reason}" = quiet ]; then
    trap yield_to_push USR1
    watch_push
fi
part_state_json=""
part_base_json=""
if [ "${docs_only}" = 0 ]; then
rm -rf -- "${CI_ROOT}"/lanes.*
ops_lane=""
rest_lane=""
go_lane=""
for part in ${run_parts}; do
    case "${part}" in
        ops) ops_lane="${part}" ;;
        ob|web) rest_lane="${rest_lane}${rest_lane:+ }${part}" ;;
        go) go_lane="${part}" ;;
    esac
done
overlapped=""
if [ -n "${ops_lane}" ] && [ -n "${rest_lane}${go_lane}" ]; then
    overlapped="${ops_lane} ${rest_lane}"
    lane_dir="$(mktemp -d "${CI_ROOT}/lanes.XXXXXX")"
    for part in ${overlapped}; do mark_pending "${part}"; done
    run_lane ${ops_lane} 9>&- &
    ops_pid=$!
    ops_wait=0
    rest_wait=0
    go_wait=0
    if [ -n "${rest_lane}" ]; then
        run_lane ${rest_lane} 9>&- &
        rest_pid=$!
        wait "${rest_pid}" || rest_wait=$?
    fi
    if [ -n "${go_lane}" ]; then
        yield_to_deploy "${lane_dir}/go.log"
        mark_pending go
        run_lane go 9>&- &
        go_pid=$!
        overlapped="${overlapped} go"
    fi
    wait "${ops_pid}" || ops_wait=$?
fi
for part in ${PARTS}; do
    if ! in_run_parts "${part}"; then
        part_state_json="${part_state_json}${part_state_json:+,}\"${part}\":\"reused\""
        part_base_json="${part_base_json}${part_base_json:+,}\"${part}\":\"${part_base[${part}]:-}\""
        printf '\n==> [ubuntu-ci] %s reused（未執行；沿用基準 %s）\n' "${part}" "${part_base[${part}]:-}" >> "${log}"
        continue
    fi
    part_state_json="${part_state_json}${part_state_json:+,}\"${part}\":\"run\""
    part_base_json="${part_base_json}${part_base_json:+,}\"${part}\":\"\""
    prc=0
    case " ${overlapped} " in
        *" ${part} "*)
            if [ "${part}" = go ]; then wait "${go_pid}" || go_wait=$?; fi
            flush_lane_log "${part}"
            if ! read -r prc part_secs 2>/dev/null < "${lane_dir}/${part}.result"; then
                case "${part}" in ops) prc="${ops_wait}" ;; go) prc="${go_wait}" ;; *) prc="${rest_wait}" ;; esac
                [ "${prc}" != 0 ] || prc=1
                part_secs=0
            fi ;;
        *)
            if [ "${part}" = go ]; then yield_to_deploy "${log}"; fi
            mark_pending "${part}"
            part_start=${SECONDS}
            run_part "${part}" "${log}" || prc=$?
            part_secs=$((SECONDS - part_start)) ;;
    esac
    printf '\n==> [ubuntu-ci] %s rc=%s secs=%s\n' "${part}" "${prc}" "${part_secs}" >> "${log}"
    case "${part}" in
        ob) ob_secs=${part_secs} ;;
        ops) ops_secs=${part_secs} ;;
        web) web_secs=${part_secs} ;;
        go) go_secs=${part_secs} ;;
    esac
    if [ "${prc}" = 0 ]; then
        if write_sha_file "${CI_ROOT}/part-success/${part}" "${sha}"; then
            rm -f -- "${CI_ROOT}/part-pending/${part}"
            if [ "${part}" = go ]; then rm -f -- "${CI_ROOT}/go-pending-scoped"; fi
        else
            echo "ubuntu-ci: 寫不下 ${part} 的成功基準，保留待驗狀態" >&2
        fi
    fi
    if [ "${prc}" != 0 ]; then
        rc="${prc}"
        failed="${failed}${failed:+,}${part}"
        case "${prc}" in
            124|137|143) interrupted="${interrupted}${interrupted:+,}${part}(rc=${prc})" ;;
            *) signal_only=0 ;;
        esac
    fi
done
stop_watch
if [ "${mode}" = full ]; then
    write_sha_file "${CI_ROOT}/part-outcomes-v1" "${sha}"
fi
else
    printf '==> [ubuntu-ci] docs-only skip (full success: %s)\n' "${full_success}" >> "${log}"
    for part in ${PARTS}; do
        part_state_json="${part_state_json}${part_state_json:+,}\"${part}\":\"reused\""
        part_base_json="${part_base_json}${part_base_json:+,}\"${part}\":\"${full_success}\""
    done
fi

go_red_tests() {
    local names flaky real
    names="$(awk '/^--- FAIL: / && !seen[$3]++ {print $3}' "${log}")"
    flaky="$(sed -nE 's/^!! flake：([^（]*\.)?([^.（]+)（go.*/\2/p' "${log}")"
    real="$(grep -vxF -f <(printf '%s\n' "${flaky:-/}") <<<"${names}" || true)"
    printf '%s' "${real:-${names}}"
}

finished="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
parts_json="$(printf '"parts":{"ob":%s,"ops":%s,"web":%s,"go":%s},"mode":"%s","select_reason":"%s","full_baseline":"%s","go_scope":"%s","go_scope_reason":"%s","go_packages":%s,"part_state":{%s},"part_base":{%s}' \
    "${ob_secs}" "${ops_secs}" "${web_secs}" "${go_secs}" "${mode}" "$(json_str "${select_reason}")" "$(json_str "${full_success}")" \
    "$(if in_run_parts go; then printf '%s' "${go_scope}"; fi)" "$(json_str "${go_scope_reason}")" "${go_packages}" "${part_state_json}" "${part_base_json}")"
irc_file="${CI_ROOT}/interrupted-${sha}"
fail_prefix=""
for old_irc in "${CI_ROOT}"/interrupted-*; do
    [ -e "${old_irc}" ] && [ "${old_irc}" != "${irc_file}" ] && rm -f -- "${old_irc}"
done
end_free_kb="$(df -Pk "${CI_ROOT}" 2>/dev/null | awk 'NR==2 {print $4}' || true)"
case "${end_free_kb}" in *[!0-9]*|'') end_free_gb=999999 ;; *) end_free_gb=$(( end_free_kb / 1048576 )) ;; esac
disk_full=0
if [ "${rc}" != 0 ] && { grep -Fq 'No space left on device' "${log}" || grep -Fq '!! 失敗時磁碟只剩' "${log}" \
    || [ "${end_free_gb}" -lt "${MIN_FREE_GB}" ]; }; then
    disk_full=1
fi
if [ "${rc}" != 0 ] && { [ "${disk_full}" = 1 ] || { [ -n "${interrupted}" ] && [ "${signal_only}" = 1 ] \
    && ! grep -Eq '^test .* \.\.\. FAILED$|^FAIL - ' "${log}"; }; }; then
    irc_count="$(cat "${irc_file}" 2>/dev/null || echo 0)"
    case "${irc_count}" in *[!0-9]*|''|0[0-9]*) irc_count=0 ;; esac
    irc_count=$((irc_count + 1))
    if [ "${disk_full}" = 1 ]; then
        reason=disk_full
        fail_kind="連續磁碟滿 3 次："
    else
        reason=interrupted
        fail_kind="連續中斷 3 次："
    fi
    if [ "${irc_count}" -lt 3 ]; then
        echo "${irc_count}" > "${irc_file}"
        if [ "${disk_full}" = 1 ]; then
            desc="$(clip_chars 120 "$(printf '磁碟滿：跑完剩 %sG（門檻 %sG），會重跑' "${end_free_gb}" "${MIN_FREE_GB}")")"
        else
            desc="$(clip_chars 120 "$(printf '中斷：%s，會重跑' "${interrupted}")")"
        fi
        if [ "${head_green}" = 0 ]; then final_status error "${desc}"; fi
        printf '{"sha":"%s","state":"error","reason":"%s","rc":%s,"interrupted_count":%s,"started":"%s","finished":"%s","log":"%s","description":"%s",%s}\n' \
            "${sha}" "${reason}" "${rc}" "${irc_count}" "${started}" "${finished}" "$(json_str "${log}")" "$(json_str "${desc}")" "${parts_json}" > "${CI_ROOT}/status.json"
        finalized=1
        exit 0
    fi
    fail_prefix="${fail_kind}"
fi
rm -f -- "${irc_file}"
if [ "${mode}" = full ]; then
    date +%s > "${CI_ROOT}/full-attempt-at" 2>/dev/null || true
    if [ "${go_uncached}" = 1 ]; then date +%s > "${CI_ROOT}/uncached-attempt-at" 2>/dev/null || true; fi
fi
if [ "${rc}" = 0 ]; then
    state=success
    case "${mode}" in
        docs_only)
            desc="docs-only skip（沿用完整成功基準 ${full_success:0:8}）" ;;
        reuse)
            desc="scoped none（沿用完整成功基準 ${full_success:0:8}）" ;;
        scoped)
            desc="scoped ${run_parts// /+}（沿用完整成功基準 ${full_success:0:8}）" ;;
        *)
            desc="ob+ops+web+go 全綠"
            echo "${sha}" > "${CI_ROOT}/full-success-sha"
            date +%s > "${CI_ROOT}/full-success-at" 2>/dev/null || true
            if [ "${go_uncached}" = 1 ]; then date +%s > "${CI_ROOT}/uncached-success-at" 2>/dev/null || true; fi ;;
    esac
    if [ "${mode}" != docs_only ] && [ "${AGM_CI_PREBUILT_POPULATE:-1}" != 0 ] && [ -x scripts/ops/go-daemon-build.sh ]; then
        printf '\n==> [ubuntu-ci] populate prebuilt daemon cache（失敗不影響 CI 結果）\n' >> "${log}"
        go_bin="${GO_BIN:-${HOME}/.local/go/bin/go}"
        [ -x "${go_bin}" ] || go_bin=go
        bounded "${log}" env GO_BIN="${go_bin}" bash scripts/ops/go-daemon-build.sh --build-web --require-clean \
            || printf '==> [ubuntu-ci] prebuilt cache populate 跳過或失敗（不影響 CI 結果）\n' >> "${log}"
    fi
else
    state=failure
    first="$(awk '/^==> \[ubuntu-ci\] .* rc=[1-9]/ {print last; exit} /^==> / {last=substr($0, 5)}' "${log}")"
    red_tests="$(grep -E '^test .* \.\.\. FAILED$' "${log}" | awk '{print $2}' || true)"
    case ",${failed}," in *,go,*) red_tests="$(printf '%s\n' "${red_tests}" "$(go_red_tests)" | sed '/^$/d')" ;; esac
    red_range=""
    desc_max=120
    if [ "${mode}" = full ] && is_sha "${full_success}" && [ "${full_success}" != "${sha}" ]; then
        red_range="；範圍 ${full_success:0:8}..${sha:0:8}"
        desc_max=$((120 - ${#red_range} - ${#fail_prefix}))
    fi
    if [ -n "${red_tests}" ]; then
        desc="$(clip_chars "${desc_max}" "$(printf '紅：%s，%s 條測試紅（%s）' "${failed}" "$(printf '%s\n' "${red_tests}" | wc -l | tr -d ' ')" "$(printf '%s\n' "${red_tests}" | head -1)")")"
    else
        desc="$(clip_chars "${desc_max}" "$(printf '紅：%s（%s）' "${failed}" "${first}")")"
    fi
    desc="${fail_prefix}${desc}${red_range}"
    if [ -n "${red_range}" ]; then printf '\n==> [ubuntu-ci] full run red range=%s..%s\n' "${full_success}" "${sha}" >> "${log}"; fi
fi
if [ -s "${CI_ROOT}/go-reuse-off" ]; then
    reuse_note="；go 快取停用"
    desc="$(clip_chars "$((120 - ${#reuse_note}))" "${desc}")${reuse_note}"
fi
final_status "${state}" "${desc}"
printf '{"sha":"%s","state":"%s","rc":%s,"started":"%s","finished":"%s","log":"%s","description":"%s",%s}\n' \
    "${sha}" "${state}" "${rc}" "${started}" "${finished}" "$(json_str "${log}")" "$(json_str "${desc}")" "${parts_json}" > "${CI_ROOT}/status.json"
echo "${sha} ${state}" > "${CI_ROOT}/last-state"
echo "${sha}" > "${CI_ROOT}/last-sha"
finalized=1
if [ "${state}" = success ] && [ "${posted_status_ok}" = 1 ]; then
    kick_update_job
fi

ls -1t "${CI_ROOT}/logs"/*.log 2>/dev/null | tail -n "+$((KEEP_LOGS + 1))" | while IFS= read -r old; do
    rm -f -- "${old}"
done
