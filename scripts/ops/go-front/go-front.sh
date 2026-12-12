#!/bin/bash
set -u -o pipefail
umask 077

TAILSCALE="${TAILSCALE_BIN:-tailscale}"
SYSTEMCTL="${SYSTEMCTL_BIN:-systemctl}"
CURL="${CURL_BIN:-curl}"
DIR="${GO_FRONT_DIR:-${HOME:?}/.local/share/agm-go-front}"
DATA_DIR="${GO_FRONT_DATA_DIR:-${HOME:?}/.config/agents-manager}"
CUTOVER_DIFF="${CUTOVER_DIFF_BIN:-$DIR/bin/cutover-diff}"
GO_URL="${GO_FRONT_GO_URL:-http://127.0.0.1:7791}"
RUST_URL="${GO_FRONT_RUST_URL:-http://127.0.0.1:7788}"
UNIT=com.agm.go-front.service
ROUTES_FILE="$DIR/routes.env"
REPORT="$DIR/compare.json"
BACKUPS="$DIR/backups"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"

BATCH_1A=/api/capabilities,/api/model-mode,/api/identity-prefs,/api/kind-prefs,/api/drafts,/api/intents,/api/panes,/api/release-triage,/api/translate-records,'/api/messages/{id}/translate-record',/api/bots/update-restart,'/api/schedules/{id}','/api/schedules/{id}/history','/api/projects/{id}/schedules','/api/projects/{id}/panes','/api/projects/{id}/deleted-bots','/api/projects/{id}/lineage','/api/projects/{id}/lineage/stats'
BATCH_1B=/api/supervisor/approvals,/api/supervisor/leases,/api/supervisor/incidents,/api/supervisor/evidence,/api/supervisor/assignments,'/api/supervisor/assignments/{id}'
BATCH_1C='/api/bots/{id}/messages'

usage() {
    cat <<'USAGE'
用法：go-front.sh <子指令> [參數]

  status                       唯讀：各入口指到哪、Go 與 Rust 是否回應、Go 開了哪些路由
  routes <清單> [--yes]        改開放的路由並重啟 Go 前門。清單是逗號分隔的路由或 1A、1B、1C，
                               直接取代整份舊清單（要 1A 加 1B 就寫 1A,1B）；'' 是全部轉 Rust
  compare                      對目前開著的路由跑 cutover-diff，報告記下正在跑的 Go 版本；只送 GET
  to-go --https <port> [--yes]   把這個 tailscale serve 入口從 Rust 改指 Go；驗證失敗自動改回
  to-rust --https <port> [--yes] 把這個入口退回 Rust，不看 Go 是否活著

會改東西的子指令沒帶 --yes 時只印出要做什麼。
可用環境變數換掉的路徑：TAILSCALE_BIN、SYSTEMCTL_BIN、CURL_BIN、CUTOVER_DIFF_BIN、
GO_FRONT_DIR、GO_FRONT_DATA_DIR、GO_FRONT_GO_URL、GO_FRONT_RUST_URL。
結束碼：0 完成；1 檢查或動作失敗；2 用法錯誤。
USAGE
}

say() { printf '%s\n' "$*"; }
warn() { printf 'go-front: %s\n' "$*" >&2; }
die() { warn "$*"; exit 1; }
bad_usage() { warn "$*"; usage >&2; exit 2; }
stamp() { printf '%s-%s' "$(date -u +%Y%m%dT%H%M%SZ)" "$$"; }
need_jq() { command -v jq >/dev/null 2>&1 || die "需要 jq"; }

ROLLBACK=""
on_exit() {
    local rc=$? undo="$ROLLBACK"
    [ -n "$undo" ] || exit "$rc"
    ROLLBACK=""
    trap '' INT TERM HUP
    "$undo"
    [ "$rc" -ne 0 ] || rc=1
    exit "$rc"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
trap '' PIPE

take_lock() {
    mkdir -p "$DIR" "$BACKUPS" || die "建不了 ${DIR}"
    exec 9>>"$DIR/lock" || die "開不了 ${DIR}/lock"
    flock -n 9 || die "另一個 go-front.sh 正在執行"
}

ts() { timeout 30 "$TAILSCALE" "$@" </dev/null 9>&-; }
sc() { timeout 60 "$SYSTEMCTL" --user "$@" </dev/null 9>&-; }

P_CODE=000
P_SERVED=""
P_BODY=""
probe() {
    local raw head
    P_CODE=000
    P_SERVED=""
    P_BODY=""
    raw=$("$CURL" -q -sS -i --noproxy '*' --max-time 5 -w '\n%{http_code}' "$1" 2>/dev/null </dev/null 9>&-) || return 1
    P_CODE="${raw##*$'\n'}"
    raw="${raw%$'\n'*}"
    raw="${raw//$'\r'/}"
    head="${raw%%$'\n\n'*}"
    P_BODY="${raw#*$'\n\n'}"
    [[ "${head,,}" == *$'\n'"x-am-served-by: go"* ]] && P_SERVED=go
    return 0
}

go_answers() { probe "$1/healthz" && [ "$P_CODE" = 200 ] && [ "$P_SERVED" = go ]; }
rust_answers() { probe "$1/api/healthz" && [ "$P_CODE" = 200 ] && [ -z "$P_SERVED" ] && [[ "${P_BODY//[[:space:]]/}" == *'"ok":true'* ]]; }

unit_pid() {
    local pid
    [ "$(sc is-active "$UNIT" 2>/dev/null)" = active ] || return 1
    pid=$(sc show -p MainPID --value "$UNIT" 2>/dev/null) || return 1
    case "$pid" in ''|0|*[!0-9]*) return 1 ;; esac
    printf '%s' "$pid"
}

running_sha() {
    local sum
    sum=$(sha256sum "/proc/$1/exe" 2>/dev/null) || return 1
    printf '%s' "${sum%% *}"
}

running_routes() {
    local kv
    [ -r "/proc/$1/environ" ] || return 1
    while IFS= read -r -d '' kv; do
        case "$kv" in
            AM_GO_READ_ROUTES=*) printf '%s' "${kv#*=}"; return 0 ;;
        esac
    done 2>/dev/null <"/proc/$1/environ"
    return 1
}

file_routes() {
    [ -r "$ROUTES_FILE" ] || return 0
    sed -n 's/^AM_GO_READ_ROUTES=//p' "$ROUTES_FILE" | tail -n 1
}

list_routes() {
    if [ -z "$1" ]; then
        say "  （空的：全部轉 Rust）"
    else
        printf '%s\n' "$1" | tr ',' '\n' | sed 's/^/  /'
    fi
}

serve_json() {
    local raw
    raw=$(ts serve status --json 2>/dev/null) || return 1
    jq -ce 'if . == null then {} elif type == "object" then . else error("shape") end' <<<"$raw" 2>/dev/null
}

entry_key() {
    jq -r --arg p "$2" '[(.Web // {}) | keys[] | select(endswith(":" + $p))] | if length == 1 then .[0] else "" end' <<<"$1" 2>/dev/null
}

root_proxy() { jq -r --arg k "$2" '.Web[$k].Handlers["/"].Proxy // ""' <<<"$1" 2>/dev/null; }
funnel_on() { jq -e --arg k "$2" '.AllowFunnel[$k] == true' <<<"$1" >/dev/null 2>&1; }
others() { jq -S --arg k "$2" 'del(.Web[$k].Handlers["/"])' <<<"$1" 2>/dev/null; }

side_of() {
    local url="${1%/}"
    url="${url/localhost/127.0.0.1}"
    case "$url" in
        "$GO_URL") printf 'Go' ;;
        "$RUST_URL") printf 'Rust' ;;
        *) printf '其他' ;;
    esac
}

point_cmd() { CMD=("$TAILSCALE" "$1" --bg --yes "--https=$2" "$3"); }
show_cmd() {
    printf ' '
    printf ' %q' "${CMD[@]}"
    printf '\n'
}
run_cmd() { timeout 30 "${CMD[@]}" </dev/null 9>&-; }

parse_entry() {
    PORT=""
    YES=0
    while [ $# -gt 0 ]; do
        case "$1" in
            --yes) YES=1 ;;
            --https) [ $# -ge 2 ] || bad_usage "--https 要接 port"; PORT="$2"; shift ;;
            --https=*) PORT="${1#*=}" ;;
            *) bad_usage "不認得的參數 $1" ;;
        esac
        shift
    done
    [[ "$PORT" =~ ^[1-9][0-9]{0,4}$ ]] && [ "$PORT" -le 65535 ] || bad_usage "要用 --https <port> 指定入口"
}

cmd_status() {
    [ $# -eq 0 ] || bad_usage "status 不接參數"
    local json pid now file port path target funnel route probe_route=""
    say "入口（tailscale serve）："
    if ! command -v jq >/dev/null 2>&1; then
        say "  沒有 jq，無法解讀"
    elif ! json=$(serve_json); then
        say "  讀不到 tailscale serve 的設定"
    else
        jq -r '. as $c | (.Web // {}) | to_entries[] | .key as $k | (.value.Handlers // {}) | to_entries[]
            | [($k | split(":") | last), .key, (.value.Proxy // "-"), (if $c.AllowFunnel[$k] == true then "funnel" else "-" end)] | @tsv' <<<"$json" |
            while IFS=$'\t' read -r port path target funnel; do
                [ "$funnel" = funnel ] && funnel="（對外公開 funnel）" || funnel=""
                say "  ${port} ${path} → ${target} [$(side_of "$target")]${funnel}"
            done
    fi
    if go_answers "$GO_URL"; then say "Go   ${GO_URL}：有回應"; else say "Go   ${GO_URL}：沒有回應（HTTP ${P_CODE}）"; fi
    if rust_answers "$RUST_URL"; then say "Rust ${RUST_URL}：有回應"; else say "Rust ${RUST_URL}：沒有正常回應（HTTP ${P_CODE}）"; fi
    file=$(file_routes)
    if ! pid=$(unit_pid); then
        say "Go 前門 ${UNIT}：沒在跑"
        say "清單檔 ${ROUTES_FILE}："
        list_routes "$file"
        return 0
    fi
    say "Go 前門 ${UNIT}：pid ${pid}，sha256 $(running_sha "$pid" || printf '讀不到')"
    if ! now=$(running_routes "$pid"); then
        say "開放的路由：行程沒有 AM_GO_READ_ROUTES，唯讀路由照程式預設全開"
        return 0
    fi
    say "開放的路由："
    list_routes "$now"
    [ "$now" = "$file" ] || say "注意：清單檔和正在跑的不同，重啟後才會套用清單檔"
    while IFS= read -r route; do
        case ",${BATCH_1A}," in *",${route},"*) ;; *) continue ;; esac
        case "$route" in ''|*'{'*) continue ;; esac
        probe_route="$route"
        break
    done < <(printf '%s\n' "$now" | tr ',' '\n')
    [ -n "$probe_route" ] || return 0
    if ! probe "$GO_URL$probe_route"; then
        say "抽查 ${probe_route}：連不上"
    elif [ "$P_SERVED" = go ]; then
        say "抽查 ${probe_route}：由 Go 回"
    else
        say "抽查 ${probe_route}：被轉給 Rust（多半是資料庫守門沒過，看 journalctl --user -u ${UNIT}）"
    fi
}

NEW_ROUTES=""
expand_routes() {
    local item part
    local -a items=() parts=()
    NEW_ROUTES=""
    [[ "$1" != *$'\n'* ]] || bad_usage "清單不能換行"
    IFS=',' read -r -a items <<<"$1"
    for item in ${items[@]+"${items[@]}"}; do
        item="${item#"${item%%[![:space:]]*}"}"
        item="${item%"${item##*[![:space:]]}"}"
        case "$item" in
            '') continue ;;
            1A) item="$BATCH_1A" ;;
            1B) item="$BATCH_1B" ;;
            1C) item="$BATCH_1C" ;;
        esac
        IFS=',' read -r -a parts <<<"$item"
        for part in "${parts[@]}"; do
            [[ "$part" =~ ^/[A-Za-z0-9/_{}.-]+$ ]] || bad_usage "不是路由也不是批次：${part}"
            case ",${NEW_ROUTES}," in *",${part},"*) continue ;; esac
            NEW_ROUTES="${NEW_ROUTES:+$NEW_ROUTES,}$part"
        done
    done
}

replace_routes_file() {
    local tmp
    tmp=$(mktemp "$DIR/.routes.XXXXXX") || return 1
    if cat >"$tmp" && sync "$tmp" && mv -f "$tmp" "$ROUTES_FILE"; then
        return 0
    fi
    rm -f "${tmp:?}"
    return 1
}

wait_front() {
    local pid now i
    for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
        if pid=$(unit_pid) && now=$(running_routes "$pid") && [ "$now" = "$1" ] && go_answers "$GO_URL"; then
            sleep 1
            [ "$(unit_pid)" = "$pid" ] && return 0
        fi
        sleep 1
    done
    return 1
}

OLD_FILE=""
undo_routes() {
    warn "新清單沒有生效，還原舊清單"
    if [ -n "$OLD_FILE" ]; then
        replace_routes_file <"$OLD_FILE" || { warn "還原失敗，舊清單在 ${OLD_FILE}"; return; }
    else
        rm -f "${ROUTES_FILE:?}" || { warn "刪不掉 ${ROUTES_FILE}"; return; }
    fi
    sc restart "$UNIT" || warn "重啟 ${UNIT} 失敗"
    if wait_front "$(file_routes)"; then
        warn "已還原舊清單，Go 前門正常"
    else
        warn "已還原舊清單，但 Go 前門沒有正常回應；要立刻退回就跑 to-rust"
    fi
}

cmd_routes() {
    local arg seen=0 list="" old
    YES=0
    for arg in "$@"; do
        case "$arg" in
            --yes) YES=1 ;;
            -*) bad_usage "不認得的參數 ${arg}" ;;
            *) [ "$seen" = 0 ] || bad_usage "只能給一份清單（用逗號分隔）"; seen=1; list="$arg" ;;
        esac
    done
    [ "$seen" = 1 ] || bad_usage "要給清單；全部轉 Rust 請寫 routes ''"
    expand_routes "$list"
    old=$(file_routes)
    say "目前清單："
    list_routes "$old"
    say "新清單："
    list_routes "$NEW_ROUTES"
    say "會做：備份並取代 ${ROUTES_FILE}，然後重啟 ${UNIT}（經過 Go 的連線會斷一下）"
    if [ "$YES" = 0 ]; then
        say "沒有執行；加 --yes 才會做"
        return 0
    fi
    take_lock
    sc cat "$UNIT" >/dev/null 2>&1 || die "${UNIT} 沒有安裝，或叫不到 systemd user manager"
    if [ -e "$ROUTES_FILE" ]; then
        OLD_FILE="$BACKUPS/routes-$(stamp).env"
        { cp "$ROUTES_FILE" "$OLD_FILE" && cmp -s "$ROUTES_FILE" "$OLD_FILE"; } || die "備份舊清單失敗，沒有改任何東西"
        say "舊清單備份在 ${OLD_FILE}"
    fi
    ROLLBACK=undo_routes
    printf 'AM_GO_READ_ROUTES=%s\n' "$NEW_ROUTES" | replace_routes_file || die "寫不進 ${ROUTES_FILE}"
    sc restart "$UNIT" || die "重啟 ${UNIT} 失敗"
    wait_front "$NEW_ROUTES" || die "重啟後 Go 前門沒有以新清單正常回應（清單有 Go 不認得的路由時會拒絕啟動）"
    ROLLBACK=""
    say "完成：Go 前門以新清單執行中"
}

cmd_compare() {
    [ $# -eq 0 ] || bad_usage "compare 不接參數"
    local pid routes sha rc tmp
    need_jq
    [ -x "$CUTOVER_DIFF" ] || die "找不到比對工具 ${CUTOVER_DIFF}"
    take_lock
    pid=$(unit_pid) || die "${UNIT} 沒在跑"
    sha=$(running_sha "$pid") || die "讀不到 Go 前門的執行檔"
    routes=$(running_routes "$pid") || die "Go 前門沒有 AM_GO_READ_ROUTES"
    [ -n "$routes" ] || die "沒有開放任何路由，沒東西可比；先用 routes 開一批"
    rm -f "${REPORT:?}" || die "刪不掉舊報告"
    tmp="$DIR/.compare.$$"
    "$CUTOVER_DIFF" --rust "$RUST_URL" --go "$GO_URL" --data-dir "$DATA_DIR" --routes "$routes" --json-out "$tmp.raw" 9>&-
    rc=$?
    [ -s "$tmp.raw" ] || die "比對工具沒有產生報告（結束碼 ${rc}）"
    if [ "$(unit_pid)" != "$pid" ] || [ "$(running_sha "$pid")" != "$sha" ]; then
        rm -f "${tmp:?}.raw"
        die "比對期間 Go 前門重啟過，這次不算，請重跑"
    fi
    jq --arg sha "$sha" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '. + {go_front: {sha256: $sha, finished_at: $at}}' "$tmp.raw" >"$tmp.out" &&
        mv -f "$tmp.out" "$REPORT" || die "寫不進 ${REPORT}"
    rm -f "${tmp:?}.raw"
    say "報告：${REPORT}"
    [ "$rc" = 0 ] || die "比對沒有通過"
}

check_report() {
    local pid sha routes missing
    [ -r "$REPORT" ] || die "沒有比對報告，先跑 compare"
    jq -e '.passed == true and .served_by_checked == true' "$REPORT" >/dev/null 2>&1 || die "最近一次比對沒有通過：${REPORT}"
    pid=$(unit_pid) || die "${UNIT} 沒在跑"
    sha=$(running_sha "$pid") || die "讀不到 Go 前門的執行檔"
    [ "$(jq -r '.go_front.sha256 // ""' "$REPORT")" = "$sha" ] || die "比對報告不是目前這個 Go 版本的，重跑 compare"
    routes=$(running_routes "$pid") || die "Go 前門沒有 AM_GO_READ_ROUTES"
    missing=$(jq -r --arg open "$routes" '[.routes[] | select(.passed == true) | .route] as $ok | (($open | split(",") | map(select(. != ""))) - $ok) | join(" ")' "$REPORT") ||
        die "讀不懂比對報告"
    [ -z "$missing" ] || die "這些開著的路由不在通過的報告裡，重跑 compare：${missing}"
    say "  報告完成於 $(jq -r '.go_front.finished_at' "$REPORT")（UTC）"
}

undo_to_go() {
    local json i
    warn "改回 Rust"
    point_cmd serve "$PORT" "$RUST_URL"
    for i in 1 2 3; do
        run_cmd >&2
        if json=$(serve_json) && [ "$(side_of "$(root_proxy "$json" "$KEY")")" = Rust ]; then
            warn "入口 ${PORT} 已改回 ${RUST_URL}"
            [ "$(others "$json" "$KEY")" = "$OTHERS" ] || warn "其他入口的設定和動手前不同，請對照 ${SERVE_BACKUP}"
            return
        fi
        sleep 1
    done
    warn "改回失敗，入口 ${PORT} 可能還指著 Go。請立刻執行："
    show_cmd >&2
    warn "動手前的設定在 ${SERVE_BACKUP}"
}

cmd_to_go() {
    local json current after i ok=0
    parse_entry "$@"
    need_jq
    [ "$YES" = 0 ] || take_lock
    say "1. Go 健康"
    go_answers "$GO_URL" || die "Go 沒有正常回應（HTTP ${P_CODE}）"
    say "2. 經 Go 拿 Rust 的 /api/healthz"
    rust_answers "$GO_URL" || die "經 Go 拿不到 Rust 的 /api/healthz（HTTP ${P_CODE}）"
    say "3. 比對報告"
    check_report
    say "4. 入口 ${PORT} 目前的設定"
    json=$(serve_json) || die "讀不到 tailscale serve 的設定"
    KEY=$(entry_key "$json" "$PORT")
    [ -n "$KEY" ] || die "找不到唯一一個 port ${PORT} 的入口"
    jq -e --arg p "$PORT" '.TCP[$p].HTTPS == true' <<<"$json" >/dev/null 2>&1 || die "port ${PORT} 不是 HTTPS 入口"
    ! funnel_on "$json" "$KEY" || die "port ${PORT} 開著 funnel（對外公開），不改；tailscale serve 會順便關掉 funnel"
    current=$(root_proxy "$json" "$KEY")
    if [ "$(side_of "$current")" = Go ]; then
        say "入口 ${PORT} 已經指到 Go，不用改"
        return 0
    fi
    [ "$(side_of "$current")" = Rust ] || die "入口 ${PORT} 的 / 目前不是指到 ${RUST_URL}，不改"
    jq -e --arg k "$KEY" '.Web[$k].Handlers["/"] | keys == ["Proxy"]' <<<"$json" >/dev/null 2>&1 || die "入口 ${PORT} 的 / 帶有額外設定，改了會遺失，不改"
    point_cmd serve "$PORT" "$GO_URL"
    say "會做：先存下完整的 serve 設定，再執行"
    show_cmd
    if [ "$YES" = 0 ]; then
        say "沒有執行；加 --yes 才會做"
        return 0
    fi
    OTHERS=$(others "$json" "$KEY") || die "讀不懂 serve 設定"
    SERVE_BACKUP="$BACKUPS/serve-$(stamp).json"
    { printf '%s\n' "$json" >"$SERVE_BACKUP" && jq -e . "$SERVE_BACKUP" >/dev/null 2>&1; } || die "存不了 serve 設定，沒有改任何東西"
    say "動手前的設定在 ${SERVE_BACKUP}"
    ROLLBACK=undo_to_go
    run_cmd || die "tailscale serve 失敗"
    after=$(serve_json) || die "改完讀不到 serve 設定"
    [ "$(side_of "$(root_proxy "$after" "$KEY")")" = Go ] || die "改完入口沒有指到 Go"
    [ "$(others "$after" "$KEY")" = "$OTHERS" ] || die "改完後其他入口的設定變了，請對照 ${SERVE_BACKUP}"
    for i in 1 2 3 4 5; do
        if go_answers "https://$KEY" && rust_answers "https://$KEY"; then ok=1; break; fi
        sleep 1
    done
    [ "$ok" = 1 ] || die "從入口驗證失敗（HTTP ${P_CODE}）"
    ROLLBACK=""
    say "完成：入口 ${PORT} 已指到 Go，從入口驗證通過。要退回："
    point_cmd serve "$PORT" "$RUST_URL"
    show_cmd
}

cmd_to_rust() {
    local json="" verb=serve after backup
    parse_entry "$@"
    KEY=""
    if command -v jq >/dev/null 2>&1 && json=$(serve_json); then
        KEY=$(entry_key "$json" "$PORT")
        if [ -n "$KEY" ]; then
            say "入口 ${PORT} 目前指到 $(root_proxy "$json" "$KEY")"
            if funnel_on "$json" "$KEY"; then verb=funnel; fi
        else
            warn "找不到唯一一個 port ${PORT} 的入口；照做會新設一個"
        fi
    else
        json=""
        warn "讀不到目前的 serve 設定，照樣可以退回"
    fi
    point_cmd "$verb" "$PORT" "$RUST_URL"
    say "退回 Rust 的完整指令，可以直接貼上執行："
    show_cmd
    if [ "$YES" = 0 ]; then
        say "沒有執行；加 --yes 才會做"
        return 0
    fi
    if [ -n "$json" ]; then
        backup="$BACKUPS/serve-$(stamp).json"
        if mkdir -p "$BACKUPS" && printf '%s\n' "$json" >"$backup"; then
            say "動手前的設定在 ${backup}"
        else
            warn "存不了動手前的設定，繼續退回"
        fi
    fi
    if ! run_cmd; then
        warn "指令失敗，入口可能還沒退回。請直接執行："
        show_cmd >&2
        exit 1
    fi
    if ! command -v jq >/dev/null 2>&1 || ! after=$(serve_json); then
        warn "指令成功，但讀不到設定來核對，請用 tailscale serve status 確認"
        return 0
    fi
    KEY=$(entry_key "$after" "$PORT")
    [ -n "$KEY" ] && [ "$(side_of "$(root_proxy "$after" "$KEY")")" = Rust ] || die "指令成功，但入口 ${PORT} 沒有指到 ${RUST_URL}"
    if [ -n "$json" ] && [ "$(others "$json" "$KEY")" != "$(others "$after" "$KEY")" ]; then
        warn "其他入口的設定和動手前不同，請對照備份"
    fi
    say "完成：入口 ${PORT} 已指到 ${RUST_URL}"
    rust_answers "https://$KEY" || warn "入口已退回，但從入口拿不到 Rust 的 /api/healthz（HTTP ${P_CODE}），請看 Rust 是否正常"
    say "已連著的 WebSocket 還掛在 Go 上，先不要停 Go 前門"
}

[ $# -gt 0 ] || bad_usage "要給子指令"
sub="$1"
shift
for arg in "$@"; do
    case "$arg" in -h|--help) usage; exit 0 ;; esac
done
case "$sub" in
    -h|--help|help) usage ;;
    status) cmd_status "$@" ;;
    routes) cmd_routes "$@" ;;
    compare) cmd_compare "$@" ;;
    to-go) cmd_to_go "$@" ;;
    to-rust) cmd_to_rust "$@" ;;
    *) bad_usage "不認得的子指令 ${sub}" ;;
esac
