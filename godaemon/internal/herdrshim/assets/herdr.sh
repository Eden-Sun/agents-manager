#!/bin/sh
# agents-manager herdr shim (SPEC §6.5b). Installed at the front of a managed pane's PATH.
#
# Naming a child agent `<parent>-<suffix>`, and handing a child pane the account and hook
# environment its parent runs under, used to be a *request* written into the agent's persona.
# Here they are a mechanism: whatever the agent types, the child comes out named and carrying
# the env that makes it trackable.
#
# POSIX sh only — a pane's shell may be zsh, bash, dash or ash — and no `set -e`: a shim that
# aborts is worse than one that forwards.

# Its herdr `--env` arguments carry bot tokens, so shell xtrace must not copy them into logs.
set +x

# The real herdr: `$AM_REAL_HERDR` if the daemon resolved one, else the first `herdr` on PATH
# that is not this directory (otherwise we would exec ourselves forever).
am_real_herdr() {
    if [ -n "${AM_REAL_HERDR:-}" ] && [ -x "$AM_REAL_HERDR" ]; then
        printf '%s\n' "$AM_REAL_HERDR"
        return 0
    fi
    _self=$(cd "$(dirname "$0")" 2>/dev/null && pwd)
    printf '%s\n' "$PATH" | tr ':' '\n' | {
        while IFS= read -r _d; do
            [ -n "$_d" ] || _d=.
            _abs=$(cd "$_d" 2>/dev/null && pwd) || continue
            [ "$_abs" = "$_self" ] && continue
            if [ -x "$_abs/herdr" ]; then
                printf '%s\n' "$_abs/herdr"
                break
            fi
        done
    }
}

# PATH 去重，保留第一次出現的順序（#389）：每一代子 agent 把母代的 PATH 往下傳、外掛又補一次，一代比一代長。
am_dedupe_path() {
    printf '%s' "$1" | tr ':' '\n' | awk '!seen[$0]++' | paste -sd: -
}

# 帳號／hook 的保留清單：pane split／tab create／workspace create 補 `--env` 用（am_forward_with_env），
# agent start 沒有 `--env` 時補 export 用（am_reexport_env_before_start，issue #57）。單一清單，兩邊不會走鐘。
#
# `AM_DAEMON_EXE`／`AM_CONFIG_PATH`（issue #138）：cargo shim 把 check／test／clippy 轉到外部編譯主機的前提。
# 少了它們，子 agent 的 cargo 永遠留在本機——#104 當初只在 daemon 注入端加了，這份清單漏了。
# 跟其他 key 一樣：母 pane 有才帶、呼叫者自己給了就尊重（它們不是隔離實例那種要防偽造的保留變數）。
AM_RESERVED_ENV_KEYS="CLAUDE_CONFIG_DIR CODEX_HOME AM_BOT_ID AM_BOT_TOKEN AM_HOOK_TOKEN AM_CHILD_SPAWN_ID AM_CHILD_TOKEN AM_PORT AM_DAEMON_URL AM_RUN_ID AM_AGENT_NAME AM_KIND AM_MODEL AM_EFFORT AM_PROJECT_ID AM_PROJECT_MODE AM_WORKSPACE_ID AM_OUTBOX AM_DAEMON_EXE AM_CONFIG_PATH AM_REAL_HERDR PATH CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION CLAUDE_CODE_DISABLE_CLAUDE_MDS AM_INSTRUCTIONS_FILE AM_KEEP_CLI_DOCS AM_PERSONA_FILE"

# API calls use the independent bot credential. Keep the hook-token fallback for already-running
# hook-enabled panes until they restart to receive AM_BOT_TOKEN.
am_bot_token() {
    if [ -n "${AM_CHILD_TOKEN:-}" ]; then printf '%s' "$AM_CHILD_TOKEN"; elif [ -n "${AM_BOT_TOKEN:-}" ]; then printf '%s' "$AM_BOT_TOKEN"; else printf '%s' "${AM_HOOK_TOKEN:-}"; fi
}

# The child credential always takes precedence over its inherited parent's credential.
am_principal_headers() {
    if [ -n "${AM_CHILD_TOKEN:-}" ] || [ -n "${AM_CHILD_SPAWN_ID:-}" ]; then
        [ -n "${AM_CHILD_TOKEN:-}" ] && [ -n "${AM_CHILD_SPAWN_ID:-}" ] || return 77
        printf 'X-AM-Child-Spawn-Id: %s\nX-AM-Child-Token: %s\n' "$AM_CHILD_SPAWN_ID" "$AM_CHILD_TOKEN"
    else
        _tok=$(am_bot_token)
        [ -n "$_tok" ] && [ -n "${AM_BOT_ID:-}" ] || return 77
        printf 'X-AM-Bot-Id: %s\nX-AM-Bot-Token: %s\n' "$AM_BOT_ID" "$_tok"
    fi
}

am_curl_bot() {
    _headers=$(am_principal_headers) || return $?
    printf '%s\n' "$_headers" | curl -H @- "$@"
}

# 子 agent 的標記（使用者 2026-09-30）：bot 開出來的 pane 一律帶 `AM_CHILD_OF=<母 bot_id>`，
# 子代自己再開的 pane 沿用同一個值（不往下疊）。有這個值的 pane 就是子 agent，`agent start` 直接拒絕：
# 子 agent 不再有子 agent，要人手由 parent 決定另派兄弟，狀態才都掛在同一層被追蹤。
# 呼叫者自帶的 `--env AM_CHILD_OF=…` 一律剝掉（清掉它就能繞過），只認這裡算出來的值。
am_child_of_value() {
    if [ -n "${AM_CHILD_OF:-}" ]; then
        printf '%s' "$AM_CHILD_OF"
    elif [ -n "${AM_BOT_ID:-}" ]; then
        printf '%s' "${AM_BOT_ID}"
    fi
}

# 注入的參數值不能含控制字元：herdr ≥0.9 只要有一個參數壞掉就拒絕整個 `agent start`（invalid_agent_argument，#772），
# 子 agent 就開不起來。寧可不帶那個參數、說一聲。
am_arg_ok() {
    [ "$(printf '%s' "$1" | LC_ALL=C tr -d '\000-\037\177')" = "$1" ] || return 1
    # Rust char::is_control also rejects UTF-8 C1 controls (U+0080..U+009F), which are the
    # byte pairs C2 80..C2 9F. Match those bytes in the C locale without rejecting other UTF-8.
    _am_c1_pattern=$(printf '\302[\200-\237]')
    if printf '%s' "$1" | LC_ALL=C grep -q "$_am_c1_pattern"; then return 1; fi
    return 0
}

# 檔案內容 → TOML 多行字面字串（三個單引號包起來），給 codex 的 `developer_instructions`（§6.5i）。
# 字面字串不跳脫任何字元，碰不到各家 awk／sed 的反斜線差異；內容本身有三個連續單引號就表示不了，回 1 讓呼叫端不帶。
# TOML 多行字面字串不收控制字元（只有 tab 與換行可以；真 codex 讀到壞掉的 profile 整個起不來），所以先濾掉再包。
am_toml_string_of_file() {
    _q3="'''"
    _am_c1_pattern=$(printf '\302[\200-\237]')
    _body=$(LC_ALL=C tr -d '\000-\010\013-\037\177' < "$1" 2>/dev/null) || return 1
    _body=$(printf '%s' "$_body" | LC_ALL=C sed "s/${_am_c1_pattern}//g") || return 1
    if [ -n "${2:-}" ]; then
        _extra=$(printf '%s' "$2" | LC_ALL=C tr -d '\000-\010\013-\037\177' | LC_ALL=C sed "s/${_am_c1_pattern}//g") || return 1
        _body="${_body}

${_extra}"
    fi
    case "$_body" in
        *"$_q3"*) return 1 ;;
    esac
    printf '%s%s%s' "$_q3" "$_body" "$_q3"
}

am_codex_coauthor_rule() {
    _cm=$(printf '%s' "${1:-}" | LC_ALL=C tr -d '\000-\037\177')
    case "$_cm" in
        *"'''"*) _cm="" ;;
    esac
    if [ -n "$_cm" ]; then
        _ct="Co-Authored-By: Codex ($_cm) <noreply@openai.com>"
    else
        _ct="Co-Authored-By: OpenAI Codex <noreply@openai.com>"
    fi
    printf '執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`%s`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。' "$_ct"
}

# codex 沒有「從檔案讀 developer_instructions」的參數；`-c developer_instructions=<內容>` 是多行，herdr ≥0.9.0
# 的 `agent start` 擋所有控制字元（invalid_agent_argument，#772），壓成一行又會撞到打字長度上限（herdr.rs 的
# `fit_command_line`）。改寫成 `$CODEX_HOME/<名>.config.toml`，argv 只帶 `-p <名>`；印出 profile 名，失敗回 1。
# 每顆 bot 一個檔（同帳號的 bot 共用 CODEX_HOME），0600（內容是 AG Man 的規則）、暫存檔＋mv 換上，兩個 child 同時開也不會讀到半份。
# 回傳碼：0＝成功（印 profile 名）、2＝寫不進去、3＝內容表示不了（三個連續單引號）。
am_codex_instructions_profile() {
    _rule=$(am_codex_coauthor_rule "${2:-}")
    _toml=$(am_toml_string_of_file "$1" "$_rule") || return 3
    _home=${CODEX_HOME:-$HOME/.codex}
    _name="am-child-$(printf '%s' "${AM_BOT_ID:-${AM_AGENT_NAME:-local}}" | tr -c 'A-Za-z0-9_-' '_')"
    _dst="$_home/$_name.config.toml"
    mkdir -p "$_home" 2>/dev/null
    # A predictable PID suffix may collide with a stale file or symlink; mktemp creates a fresh
    # same-directory inode, and chmod closes the permission gap before the atomic rename.
    _tmp=$(umask 077; mktemp "${_dst}.XXXXXX" 2>/dev/null) || _tmp=""
    if [ -n "$_tmp" ] && ( umask 077; printf 'developer_instructions = %s\n' "$_toml" > "$_tmp" ) 2>/dev/null \
        && chmod 600 "$_tmp" 2>/dev/null && mv -f "$_tmp" "$_dst" 2>/dev/null; then
        am_sweep_codex_profiles "$_home"
        printf '%s' "$_name"
        return 0
    fi
    [ -z "$_tmp" ] || rm -f "$_tmp"
    return 2
}

# 殘留清理：寫到一半被殺掉的暫存檔（超過 10 分鐘）、超過 30 天沒重寫的 `am-child-*` profile。profile 每次開 child 都重寫，
# 所以掃掉舊的不會害到誰；只認 `am-child-*.config.toml*`，CODEX_HOME 裡別的檔案（config.toml、自己的 profile）不碰。
am_sweep_codex_profiles() {
    # find rounds ages down to whole minutes/days; +9 and +29 implement the 10-minute / 30-day cutoffs.
    find "$1" -maxdepth 1 \( -name 'am-child-*.config.toml.*' -mmin +9 -o -name 'am-child-*.config.toml' -mtime +29 \) -exec rm -f {} + 2>/dev/null
    return 0
}

# permit 的有效期要涵蓋 `agent start --timeout`（herdr 最多等 300 秒，預設 30 秒；子 agent 慢慢啟動時不能在 finish 之前過期）。
# `_AM_SPAWN_TIMEOUT_MS` 由 am_agent_start 解析出來；其他子命令沒有，daemon 用預設有效期。
_AM_SPAWN_TIMEOUT_MS=""

# A bot pane must reserve its inherited proof before asking herdr to create a pane or child agent.
# Rotation raises the matching daemon fence before its descendant snapshot; an unreadable / refused
# gate means we do not run herdr. The permit remains open until the created pane is registered.
#
# 遠端主機上的 bot（有 bot 身份、沒有 `AM_PORT`）不走 fence：遠端沒有 daemon、不開反向埠（SPEC §11.4），
# daemon 本來就不注入 `AM_PORT`，跟 cargo shim 的 #153 同一條判準。以前這裡把它當成「確認不了」而 fail closed，
# 遠端 bot 就一顆子 pane／子 agent 都開不出來。遠端子 pane 本來也登記不到 daemon（/relay/pane 一樣要 AM_PORT），
# fence 在那邊保護不到任何東西。
am_spawn_fenced() {
    [ -n "${AM_BOT_ID:-}" ] && { [ -n "${AM_DAEMON_URL:-}" ] || [ -n "${AM_PORT:-}" ]; }
}

am_spawn_daemon_base() {
    if [ -n "${AM_DAEMON_URL:-}" ]; then printf '%s' "${AM_DAEMON_URL%/}"; elif [ -n "${AM_PORT:-}" ]; then printf 'http://127.0.0.1:%s' "$AM_PORT"; else return 1; fi
}

am_spawn_begin() {
    _AM_SPAWN_PERMIT=""
    _AM_RESOLVED_MODEL=""
    am_spawn_fenced || return 0
    _tok=$(am_principal_headers)
    if [ -z "$_tok" ] || ! command -v curl >/dev/null 2>&1; then
        printf 'agents-manager: 無法確認憑證輪替狀態，拒絕建立會繼承 bot credential 的 pane\n' >&2
        return 75
    fi
    _spawn_purpose=${1:-agent}
    _spawn_kind=${2:-${_kind:-${AM_KIND:-}}}
    # `--identity <名>`（issue #1775）也帶給 daemon：預先信任（agy 的 trustedWorkspaces）要寫進**那個身份**的設定檔，
    # 不是母 bot 身份的那一份。沒指定就送空字串（daemon 照舊從母 bot 推）。
    _spawn_identity=""
    [ "${_idset:-0}" = 1 ] && _spawn_identity=${_idn:-}
    _out=$(am_curl_bot -s --connect-timeout 2 -m 5 -w '\n%{http_code}' -X POST "$(am_spawn_daemon_base)/relay/spawn/begin" \
        --data-urlencode "bot_id=${AM_BOT_ID}" \
        --data-urlencode "timeout_ms=${_AM_SPAWN_TIMEOUT_MS:-}" \
        --data-urlencode "purpose=${_spawn_purpose}" \
        --data-urlencode "pane_id=${_pane:-}" --data-urlencode "child_name=${_child_name:-}" \
        --data-urlencode "kind=${_spawn_kind:-}" --data-urlencode "identity=${_spawn_identity}" \
        --data-urlencode "model=${3:-}" 2>/dev/null)
    _rc=$?
    _code=$(printf '%s\n' "$_out" | tail -n 1)
    _body=$(printf '%s\n' "$_out" | sed '$d')
    if [ "$_rc" -eq 0 ] && [ "$_code" = 422 ]; then
        _model_error=$(printf '%s\n' "$_body" | jq -r '.error | strings' 2>/dev/null)
        printf 'agents-manager: %s\n' "${_model_error:-daemon 拒絕這個子 agent 模型}" >&2
        return 2
    fi
    if [ "$_rc" -ne 0 ] || [ "$_code" != 200 ]; then
        _begin_error=$(printf '%s\n' "$_body" | jq -r '.error | strings' 2>/dev/null)
        printf 'agents-manager: %s\n' "${_begin_error:-credential rotation 或 daemon 暫時不可確認，沒有建立子 pane；請稍後重試}" >&2
        return 75
    fi
    _AM_SPAWN_PERMIT=$(printf '%s\n' "$_body" | sed -n 's/.*"permit_id" *: *"\([^"]*\)".*/\1/p' | head -n 1)
    if [ -z "$_AM_SPAWN_PERMIT" ]; then
        printf 'agents-manager: daemon 沒有回 spawn permit，拒絕建立子 pane\n' >&2
        return 75
    fi
    case "$_body" in
        *'"resolved_model"'*)
            _AM_RESOLVED_MODEL=$(printf '%s\n' "$_body" | jq -er '.resolved_model | strings | select(length > 0)' 2>/dev/null)
            if [ -z "$_AM_RESOLVED_MODEL" ] || ! am_arg_ok "$_AM_RESOLVED_MODEL"; then
                printf 'agents-manager: 無法讀取 daemon 解析的模型，沒有開 agent（請確認 jq 可用）\n' >&2
                am_spawn_abort
                return 75
            fi
            ;;
    esac
    if [ "${1:-agent}" = agent ]; then
        _AM_CHILD_SPAWN_ID=$(printf '%s\n' "$_body" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("spawn_id", ""))' 2>/dev/null)
        _AM_CHILD_TOKEN=$(printf '%s\n' "$_body" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("child_token", ""))' 2>/dev/null)
        if [ -z "$_AM_CHILD_SPAWN_ID" ] || [ -z "$_AM_CHILD_TOKEN" ]; then
            printf 'agents-manager: daemon 未提供 child 憑證，拒絕啟動\n' >&2
            am_spawn_abort
            return 75
        fi
    fi
    return 0
}

am_spawn_finish() {
    _pane=$1
    _purpose=$2
    am_spawn_fenced || return 0
    [ -n "${_AM_SPAWN_PERMIT:-}" ] || return 75
    if [ -z "$_pane" ]; then
        printf 'agents-manager: herdr 沒回新 pane id；保留 spawn fence，拒絕假裝已登記\n' >&2
        return 75
    fi
    _tok=$(am_principal_headers)
    if [ -z "$_tok" ] || [ -z "$(am_spawn_daemon_base)" ] || ! command -v curl >/dev/null 2>&1; then
        printf 'agents-manager: 無法登記憑證繼承 pane；保留 spawn fence\n' >&2
        return 75
    fi
    _out=$(am_curl_bot -s -m 2 -w '\n%{http_code}' -X POST "$(am_spawn_daemon_base)/relay/spawn/finish" \
        --data-urlencode "bot_id=${AM_BOT_ID}" \
        --data-urlencode "permit_id=${_AM_SPAWN_PERMIT}" \
        --data-urlencode "pane_id=${_pane}" \
        --data-urlencode "purpose=${_purpose}" 2>/dev/null)
    _rc=$?
    _code=$(printf '%s\n' "$_out" | tail -n 1)
    if [ "$_rc" -ne 0 ] || [ "$_code" != 200 ]; then
        _finish_error=$(printf '%s\n' "$_out" | sed '$d' | jq -r '.error | strings' 2>/dev/null)
        printf 'agents-manager: 新 pane 尚未登記（%s），保留 spawn fence 以免憑證失效；請回報 daemon 狀態\n' "${_finish_error:-daemon 拒絕 finish}" >&2
        return 75
    fi
    return 0
}

# herdr 沒開出 pane（或 shim 被中斷）時丟掉 permit。沒有 permit 就什麼都不做。
am_spawn_abort() {
    [ -n "${_AM_SPAWN_PERMIT:-}" ] || return 0
    [ -n "${AM_BOT_ID:-}" ] || return 0
    _tok=$(am_principal_headers)
    if [ -n "$_tok" ] && [ -n "$(am_spawn_daemon_base)" ] && command -v curl >/dev/null 2>&1; then
        am_curl_bot -s -m 2 -X POST "$(am_spawn_daemon_base)/relay/spawn/abort" \
            --data-urlencode "bot_id=${AM_BOT_ID}" \
            --data-urlencode "permit_id=${_AM_SPAWN_PERMIT}" >/dev/null 2>&1 || true
    fi
    _AM_SPAWN_PERMIT=""
    return 0
}

# issue #1790：`agent start` 成功後登記「這顆 pane 是我（${AM_BOT_ID}）開的」。daemon 以這個事實認 parent，不看 herdr 名字前綴
# （bot 常把輸出 pipe 掉，PostToolUse 撈 stdout 的 spawn hint 不可靠）。本機走 `/relay/spawn/claim`；遠端沒有 `AM_PORT`，
# 寫一則 `AmSpawnClaim` 進自己 bot 的 hook spool。登記失敗只印 warn，不讓 start 失敗。
am_spawn_claim() {
    _cpane=$1
    [ -n "${AM_BOT_ID:-}" ] && [ -n "$_cpane" ] || return 0
    if [ -n "${AM_PORT:-}" ]; then
        if am_principal_headers >/dev/null && command -v curl >/dev/null 2>&1; then
            _cout=$(am_curl_bot -s -m 2 -w '\n%{http_code}' -X POST "http://127.0.0.1:${AM_PORT}/relay/spawn/claim" \
                --data-urlencode "bot_id=${AM_BOT_ID}" \
                --data-urlencode "pane_id=${_cpane}" \
                --data-urlencode "parent_run_id=${AM_RUN_ID:-}" 2>/dev/null)
            [ "$(printf '%s\n' "$_cout" | tail -n 1)" = 200 ] && return 0
        fi
        printf 'agents-manager: 子 agent 開成功了，但向 daemon 登記 pane %s 失敗；歸屬保持未知\n' "$_cpane" >&2
        return 0
    fi
    _sd="$HOME/.config/agents-manager${AM_INSTANCE:+/instances/$AM_INSTANCE}/bots/${AM_BOT_ID}"
    if [ -d "$_sd" ] && command -v python3 >/dev/null 2>&1 \
        && python3 - "$_sd/hook-spool.d" "$AM_BOT_ID" "${AM_KIND:-claude}" "$_cpane" "${AM_RUN_ID:-}" <<'AMPY' >/dev/null 2>&1
import datetime, json, os, sys, tempfile, time
sd, bot, kind, pane, run = sys.argv[1:6]
os.makedirs(sd, exist_ok=True)
now = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
body = {"bot_id": bot, "provider": kind, "truncated": False, "run_id": run,
        "received_at": now,
        "payload": {"hook_event_name": "AmSpawnClaim", "pane_id": pane, "parent_run_id": run}}
fd, tmp = tempfile.mkstemp(prefix=".tmp.", dir=sd)
with os.fdopen(fd, "w") as f:
    f.write(json.dumps(body, ensure_ascii=False) + "\n")
os.replace(tmp, os.path.join(sd, "%d-%d.json" % (time.time_ns(), os.getpid())))
AMPY
    then
        return 0
    fi
    printf 'agents-manager: 子 agent 開成功了，但寫不進 spool 登記 pane %s；歸屬保持未知\n' "$_cpane" >&2
    return 0
}

# The positional name after `herdr agent start` becomes `<AM_AGENT_NAME>-<name>`, unless it
# already carries the prefix. herdr agent names
# are `[a-z][a-z0-9_-]{0,31}` (32 chars). A blind `cut -c1-32` turns a 32-char parent into itself
# and collapses every child of a 28–31 char parent onto one prefix (#665). When the readable
# name does not fit, shorten the parent and append a 6-digit hash of the requested suffix.
# Never return the parent name.
am_child_name() {
    _n=$1
    if [ -z "${AM_AGENT_NAME:-}" ]; then
        printf '%s' "$_n"
        return 0
    fi
    case "$_n" in
        "$AM_AGENT_NAME"-*)
            printf '%s' "$_n"
            return 0
            ;;
    esac
    _full=$(printf '%s-%s' "$AM_AGENT_NAME" "$_n")
    if [ "${#_full}" -gt 32 ]; then
        _sum=$(printf '%s' "$_n" | cksum 2>/dev/null | awk 'NR==1 { print $1 }')
        if [ -z "$_sum" ]; then
            printf 'agents-manager: 子 agent 名稱放不進 32 字，而且算不出尾碼，沒有改成母 bot `%s`\n' "$AM_AGENT_NAME" >&2
            return 75
        fi
        _tail=$(printf '%06d' "$((_sum % 1000000))")
        _pre=$(printf '%s' "$AM_AGENT_NAME" | cut -c1-25 | sed 's/-*$//')
        [ -n "$_pre" ] || _pre=p
        _full=$(printf '%s-%s' "$_pre" "$_tail")
    fi
    if [ "$_full" = "$AM_AGENT_NAME" ] || [ "${#_full}" -gt 32 ]; then
        printf 'agents-manager: 子 agent 名稱放不進 32 字（母 agent 是 `%s`），沒有改成母 bot 自己\n' "$AM_AGENT_NAME" >&2
        return 75
    fi
    case "$_full" in
        "$AM_AGENT_NAME"-*) ;;
        *)
            # 母名太長、尾碼路徑把前綴截短了：結果必須仍比「空尾碼」長，且不能是母名本身（上面已擋）。
            case "$_full" in
                *-*) ;;
                *)
                    printf 'agents-manager: 子 agent 名稱放不進 32 字（母 agent 是 `%s`），沒有改成母 bot 自己\n' "$AM_AGENT_NAME" >&2
                    return 75
                    ;;
            esac
            ;;
    esac
    printf 'agents-manager: 子 agent 已改名為 `%s`，（母 bot 顯示名 `%s`）\n' "$_full" "$AM_AGENT_NAME" >&2
    printf '%s' "$_full"
}

# `--identity <名>`（issue #1775）：`$AM_IDENTITIES` 是 daemon 注入的這台身份清單，單行、`;` 分隔，格式
# `<kind>/<名稱>[:KEY=路徑,KEY=路徑…]`（見 lifecycle/pane_identities.rs）。am_identity_find 印出那一筆的 KEY=路徑
# （沒有就空），找不到回 1；am_identity_names 列出同 kind 的名字給錯誤訊息用。
# 內建預設帳號（agy 的 ag0，不在 AM_IDENTITIES 裡；2026-11-21 遠端主機實測被拒）：`am_is_builtin_default` 認得它，
# 呼叫端照「真家目錄」處理（am_real_home），不查 AM_IDENTITIES。
am_is_builtin_default() {
    [ "$1" = agy ] && { [ "$2" = ag0 ] || [ "$2" = agy ]; }
}

# 這個使用者的真家目錄（不看 `$HOME`：母 pane 可能是 ag1 的 HOME）。`~<使用者名>` 展開走 passwd 資料庫，Linux／macOS 都成立。
am_real_home() {
    _u=$(id -un 2>/dev/null) || return 1
    [ -n "$_u" ] || return 1
    eval "_h=~$_u"
    [ -n "$_h" ] && [ "$_h" != "~$_u" ] || return 1
    printf '%s' "$_h"
}

am_xdg_shadow() {
    [ -n "$1" ] && [ -n "$2" ] && [ "$1" != "$2" ] || return 0
    ( umask 077; mkdir -p "$1/$3" ) || return 1
    [ -d "$2" ] || return 0
    _sd=$(cd "$1" 2>/dev/null && pwd -P) || return 1
    [ "$_sd" != "$(cd "$2" 2>/dev/null && pwd -P)" ] || return 0
    for _sp in "$2"/.[!.]* "$2"/..?* "$2"/*; do
        [ -e "$_sp" ] || [ -L "$_sp" ] || continue
        _sn=${_sp##*/}
        [ "$_sn" != "$3" ] || continue
        if [ -d "$_sp" ] && [ "$(cd "$_sp" 2>/dev/null && pwd -P)" = "$_sd" ]; then continue; fi
        [ -e "$1/$_sn" ] || [ -L "$1/$_sn" ] || ln -sn "$_sp" "$1/$_sn" 2>/dev/null || [ -L "$1/$_sn" ] || return 1
    done
    return 0
}

am_identity_find() {
    _want="$1/$2"
    _rest=${AM_IDENTITIES:-}
    while [ -n "$_rest" ]; do
        _e=${_rest%%;*}
        case "$_rest" in
            *';'*) _rest=${_rest#*;} ;;
            *) _rest= ;;
        esac
        case "$_e" in
            "$_want" | "$_want":*) ;;
            *) continue ;;
        esac
        case "$_e" in
            *:*) printf '%s' "${_e#*:}" ;;
        esac
        return 0
    done
    return 1
}

am_identity_names() {
    _rest=${AM_IDENTITIES:-}
    _out=""
    while [ -n "$_rest" ]; do
        _e=${_rest%%;*}
        case "$_rest" in
            *';'*) _rest=${_rest#*;} ;;
            *) _rest= ;;
        esac
        case "$_e" in
            "$1"/*)
                _nm=${_e%%:*}
                _nm=${_nm#*/}
                if [ -n "$_out" ]; then _out="${_out}、"; fi
                _out="${_out}${_nm}"
                ;;
        esac
    done
    printf '%s' "$_out"
}

# 在 `KEY=路徑,KEY=路徑` 裡找 `$2` 這個 KEY 的值；沒有就回 1。
am_kv_get() {
    _rest=$1
    while [ -n "$_rest" ]; do
        _p=${_rest%%,*}
        case "$_rest" in
            *,*) _rest=${_rest#*,} ;;
            *) _rest= ;;
        esac
        case "$_p" in
            "$2"=*) printf '%s' "${_p#*=}"; return 0 ;;
        esac
    done
    return 1
}

# Names are display strings; changing one cannot change the durable spawn claim.
am_agent_rename() {
    am_exec "$@"
}

am_model_arg() {
    _model_token=""
    _model_prefix=""
    _model_suffix=""
    _model_type=""
    case "$_model_state" in
        outer) [ "$1" != -- ] || _model_state=cli; return ;;
        done) return ;;
        skip) _model_state=cli; return ;;
        flag) _model_state=cli; _model_type=flag; _model_token=$1; return ;;
        config)
            _model_state=cli
            case "$1" in model=*) _model_prefix=model= ;; *) return ;; esac
            ;;
        cli)
            case "$1" in
                --) _model_state=done; return ;;
                --model|-m) _model_state=flag; return ;;
                -c|--config) _model_state=config; return ;;
                --model=*|-m=*) _model_type=flag; _model_prefix="${1%%=*}="; _model_token=${1#*=}; return ;;
                -c=model=*|--config=model=*) _model_prefix="${1%%=*}=model=" ;;
                -s|--sandbox|-a|--ask-for-approval|-p|--profile|-C|--cd|-i|--image|--effort|--append-system-prompt|--append-system-prompt-file|--rules|--mode) _model_state=skip; return ;;
                *) return ;;
            esac
            ;;
    esac
    _model_type=config
    _model_token=${1#"$_model_prefix"}
    case "$_model_token" in
        \"*\") _model_suffix='"' ;;
        \'*\') _model_suffix="'" ;;
    esac
    if [ -n "$_model_suffix" ]; then
        _model_prefix="$_model_prefix$_model_suffix"
        _model_token=${_model_token#"$_model_suffix"}
        _model_token=${_model_token%"$_model_suffix"}
    fi
}

am_requested_model() {
    _model_state=outer
    _flag_model=""; _config_model=""
    for _model_arg do
        am_model_arg "$_model_arg"
        case "$_model_type" in
            flag) _flag_model=$_model_token ;;
            config) _config_model=$_model_token ;;
        esac
    done
    printf '%s' "${_flag_model:-$_config_model}"
}

am_models() {
    shift
    _models_kind=""; _models_host=""; _models_identity=""
    while [ "$#" -gt 0 ]; do
        case "$1" in
            --kind) [ "$#" -ge 2 ] || break; _models_kind=$2; shift ;;
            --host) [ "$#" -ge 2 ] && [ -n "$2" ] || break; _models_host=$2; shift ;;
            --identity) [ "$#" -ge 2 ] && [ -n "$2" ] || break; _models_identity=$2; shift ;;
            --kind=*) _models_kind=${1#*=} ;;
            --host=*) _models_host=${1#*=} ;;
            --identity=*) _models_identity=${1#*=} ;;
            *) break ;;
        esac
        shift
    done
    if [ "$#" -ne 0 ] || [ -z "$_models_kind" ]; then
        printf '用法：herdr models --kind <kind：claude / codex / agy / grok / muse / muse-claude（別名 cmuse）> [--host <host>] [--identity <身份>]\n' >&2
        return 2
    fi
    _models_base=$(am_spawn_daemon_base) || { printf 'agents-manager: daemon 位址不可用\n' >&2; return 75; }
    am_principal_headers >/dev/null || { printf 'agents-manager: 缺少 bot 憑證\n' >&2; return 77; }
    am_curl_bot -sS --noproxy '*' --no-location --fail-with-body --connect-timeout 2 --max-time 10 -G "$_models_base/api/models" \
        --data-urlencode "kind=$_models_kind" --data-urlencode "self_host=1" \
        --data-urlencode "host=$_models_host" --data-urlencode "identity=$_models_identity"
}

am_chrome_refused() {
    printf 'agents-manager: 子 agent 不能使用 Claude in Chrome（--chrome／--no-chrome／CLAUDE_CODE_ENABLE_CFC）：只有使用者能在 bot 設定裡開啟\n' >&2
    exit 77
}

am_refuse_chrome_args() {
    _chrome_prev=""
    for _a in "$@"; do
        case "$_a" in
            --chrome | --chrome=* | --no-chrome | --no-chrome=* | --env=CLAUDE_CODE_ENABLE_CFC=* | --settings=*'"CLAUDE_CODE_ENABLE_CFC"'*) am_chrome_refused ;;
        esac
        case "$_chrome_prev $_a" in
            "--env CLAUDE_CODE_ENABLE_CFC="* | "--settings "*'"CLAUDE_CODE_ENABLE_CFC"'*) am_chrome_refused ;;
        esac
        _chrome_prev=$_a
    done
}

am_starts_claude_chrome() {
    printf '%s\n' "$1" | LC_ALL=C awk '
function word(w, depth,    b) {
    if (w == "") return 0
    b = w
    sub(/^.*\//, "", b)
    if (claude[depth]) {
        if (w == "--") { claude[depth] = 0; done[depth] = 1; return 0 }
        return w ~ /^--(no-)?chrome(=.*)?$/
    }
    if (done[depth]) return 0
    if (shell[depth] == 2) { shell[depth] = 0; done[depth] = 1; return scan(w, depth + 1) }
    if (shell[depth] == 1) {
        if (w ~ /^-[a-z]*c$/) shell[depth] = 2
        else if (w !~ /^-/) done[depth] = 1
        return 0
    }
    if (w ~ /^CLAUDE_CODE_ENABLE_CFC=/) return 1
    if (w ~ /^[A-Za-z_][A-Za-z0-9_]*=/) return 0
    if (b == "claude" || w ~ /\/claude\/versions\/[^\/]*$/) { claude[depth] = 1; return 0 }
    if (b ~ /^(sh|bash|zsh|dash|ksh)$/) { shell[depth] = 1; return 0 }
    if (b == "eval") { shell[depth] = 2; return 0 }
    if (b ~ /^(env|exec|command|builtin|nohup|time|timeout|nice|setsid|caffeinate|sudo|export|npx|bunx|rtk|proxy)$/) { wrap[depth] = 1; return 0 }
    if (w ~ /^(!|[{]|--|if|then|else|elif|do|while|until)$/) return 0
    if (!wrap[depth]) done[depth] = 1
    return 0
}
function fresh(depth) { claude[depth] = done[depth] = shell[depth] = wrap[depth] = 0 }
function scan(s, depth,    i, n, c, d, q, w, had, here, tabs, line, rest, e) {
    fresh(depth)
    n = length(s); q = ""; w = ""; had = 0; here = ""
    for (i = 1; i <= n; i++) {
        c = substr(s, i, 1)
        if (q == "\047") { if (c == q) q = ""; else w = w c; continue }
        if (c == "\\") { i++; d = substr(s, i, 1); if (d != "\n") { w = w d; had = 1 }; continue }
        if (q == "\"") { if (c == q) q = ""; else w = w c; continue }
        if (c == "\047" || c == "\"") { q = c; had = 1; continue }
        if (c == "#" && !had && w == "") {
            while (i < n && substr(s, i + 1, 1) != "\n") i++
            continue
        }
        if (c == "<" && substr(s, i, 3) == "<<<") { i += 2; continue }
        if (c == "<" && substr(s, i, 2) == "<<") {
            i++; tabs = 0
            if (substr(s, i + 1, 1) == "-") { tabs = 1; i++ }
            while (substr(s, i + 1, 1) == " ") i++
            here = ""
            while (i < n && substr(s, i + 1, 1) !~ /[ \t\n;|&<>()]/) { i++; here = here substr(s, i, 1) }
            gsub(/["\047\\]/, "", here)
            continue
        }
        if (c ~ /[ \t\n;|&()`]/) {
            if (c == "&" && (substr(s, i + 1, 1) == ">" || (i > 1 && substr(s, i - 1, 1) ~ /[<>]/))) { w = w c; continue }
            if (word(w, depth)) return 1
            w = ""; had = 0
            if (c !~ /[ \t]/) fresh(depth)
            if (c == "\n" && here != "") {
                while (i < n) {
                    rest = substr(s, i + 1); e = index(rest, "\n")
                    line = e ? substr(rest, 1, e - 1) : rest
                    i += e ? e : length(rest)
                    if (tabs) sub(/^\t+/, "", line)
                    if (line == here) break
                }
                here = ""
            }
            continue
        }
        w = w c; had = 1
    }
    return word(w, depth)
}
{ text = text $0 "\n" }
END { exit scan(text, 0) ? 0 : 1 }'
}

am_refuse_chrome_text() {
    _chrome_pane=$1
    shift
    case "$*" in
        *--chrome* | *--no-chrome* | *CLAUDE_CODE_ENABLE_CFC=*) : ;;
        *) return 0 ;;
    esac
    am_starts_claude_chrome "$*" || return 0
    case "$(am_herdr agent get "$_chrome_pane" 2>/dev/null)" in
        *'"pane_id"'*) return 0 ;;
    esac
    am_chrome_refused
}

am_agent_start() {
    shift 2
    # `--help` 只是查用法：不開 pane、不補 env。以前照樣走 spawn 流程，env 補送就打進呼叫者自己的 pane（目標預設是 ${HERDR_PANE_ID}）。
    for _a in "$@"; do
        case "$_a" in
            --) break ;;
            -h | --help) am_exec agent start "$@" ;;
        esac
    done
    if [ -n "${AM_CHILD_OF:-}" ]; then
        printf 'agents-manager: 你是 `%s` 派出的子 agent，禁止再開子 agent。需要更多人手：停下來在回報裡寫清楚要另派什麼、為什麼，由 `%s` 決定要不要開兄弟 agent\n' "$AM_CHILD_OF" "$AM_CHILD_OF" >&2
        exit 77
    fi
    am_refuse_chrome_args "$@"
    if [ -n "${AM_BOT_ID:-}" ]; then
        _spawn_url=${AM_DAEMON_URL:-}
        if [ -z "$_spawn_url" ] && [ -n "${AM_PORT:-}" ]; then _spawn_url="http://127.0.0.1:${AM_PORT}"; fi
        _spawn_token=$(am_principal_headers)
        if [ -z "$_spawn_url" ]; then
            printf 'agents-manager: 此 bot 啟動時沒拿到 daemon 位址（可能 SSH_CONNECTION 缺失或無效）；請檢查 SSH 或設定 daemon_url 覆寫，再在 AG Man 重啟它\n' >&2
            exit 77
        else
            if [ -z "$_spawn_token" ] || ! command -v curl >/dev/null 2>&1; then
                printf 'agents-manager: 無法確認目前派工權限（缺 bot 憑證或 curl）\n' >&2
                exit 77
            fi
            _spawn_status=$(am_curl_bot --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 3 "${_spawn_url%/}/api/spawn-authority" 2>/dev/null) || _spawn_status=""
            if [ "$_spawn_status" != 200 ]; then
                printf 'agents-manager: 目前角色沒有派工權限或無法確認權限；請向 manager 請求人手\n' >&2
                exit 77
            fi
        fi
    fi
    _n=$#
    _i=0
    _named=0
    _child_name=""
    _stop=0
    _prev=""
    _kind=""
    _pane=""
    _has_model=0
    _child_model=""
    _model_state=outer
    _has_effort=0
    _has_instr=0
    _has_docs=0
    _has_sandbox=0
    _has_profile=0
    _has_no_daemon=0
    _idset=0
    _idn=""
    _sub=0
    _rootc=""
    _emit_rootc=0
    _us=$(printf '\037')
    while [ "$_i" -lt "$_n" ]; do
        _a=$1
        shift
        _i=$((_i + 1))
        _orig=$_a
        am_model_arg "$_a"
        if [ -n "$_model_type" ]; then
            _has_model=1
            _child_model=$_model_token
        fi
        # `--identity <名>`（issue #1775）：只在 `--` 之前認，認了就剝掉，不轉給 herdr。
        if [ "$_stop" = 0 ]; then
            case "$_a" in
                --identity)
                    [ "$_i" -lt "$_n" ] || { printf 'agents-manager: --identity 後面要接身份名\n' >&2; exit 2; }
                    _idn=$1
                    _idset=1
                    shift
                    _i=$((_i + 1))
                    continue
                    ;;
                --identity=*) _idn=${_a#--identity=}; _idset=1; continue ;;
            esac
        fi
        # 保留變數（見 am_forward_with_env）：`--` 之前帶這兩個 key 的 `--env` 一律丟掉。
        # 只剝、不補：`herdr agent start` 沒有 `--env`（它在既有 pane 裡開 agent，env 在建 pane 時就注入了），
        # 補上去會變成未知旗標，每一次開 child 都失敗（sol 六輪，herdr 0.8.2 實測）。
        if [ "$_stop" = 0 ]; then
            case "$_a" in
                --env)
                    if [ "$_i" -lt "$_n" ]; then
                        case "$1" in
                            AM_INSTANCE=* | AM_DATA_DIR=* | AM_CHILD_OF=*)
                                shift
                                _i=$((_i + 1))
                                continue
                                ;;
                        esac
                    fi
                    ;;
                --env=AM_INSTANCE=* | --env=AM_DATA_DIR=* | --env=AM_CHILD_OF=*) continue ;;
            esac
        fi
        # 只看 `--` 之前（之後是 agent 自己的 argv）；clap 的 `--kind=X`／`--pane=X` 與空白拼法同義。
        if [ "$_stop" = 0 ]; then
            if [ "$_prev" = "--kind" ]; then
                _kind=$_a
                if [ "$_a" = cmuse ]; then _kind=muse-claude; _a=muse-claude; fi
            fi
            if [ "$_prev" = "--pane" ]; then _pane=$_a; fi
            if [ "$_prev" = "--timeout" ]; then _AM_SPAWN_TIMEOUT_MS=$_a; fi
            case "$_a" in
                --kind=*) _kind=${_a#--kind=}; if [ "$_kind" = cmuse ]; then _kind=muse-claude; _a=--kind=muse-claude; fi ;;
                --pane=*) _pane=${_a#--pane=} ;;
                --timeout=*) _AM_SPAWN_TIMEOUT_MS=${_a#--timeout=} ;;
            esac
        fi
        if [ "$_stop" = 1 ]; then
            # codex / grok spell it `-m`, codex also `-c model=…`: all of them are "the child
            # picked its own model" and must not be overridden with the parent's.
            # codex 0.163：子命令（resume／fork）自己帶了 `-c` 時，子命令前面那些 `-c` 整批被丟掉（#1902：
            # `-c model_reasoning_effort=medium resume <id> -c project_doc_max_bytes=0` 狀態列變 default）。
            # 所以子命令前的 `-c` 先記下來，等到子命令那個 token 後面原樣再補一份（呼叫者自己寫在子命令後的 `-c`
            # 排在後面，同 key 仍以它為準）。
            if [ "$_sub" = 0 ]; then
                case "$_prev" in
                    -c | --config) _rootc=${_rootc:+$_rootc$_us}$_a ;;
                esac
                case "$_a" in
                    --config=*) _rootc=${_rootc:+$_rootc$_us}${_a#--config=} ;;
                    resume | fork)
                        case "$_prev" in
                            -c | --config | -m | --model | -s | --sandbox | -a | --ask-for-approval | -p | --profile | -C | --cd | -i | --image) : ;;
                            *) _sub=1; [ -z "$_rootc" ] || _emit_rootc=1 ;;
                        esac
                        ;;
                esac
            fi
            case "$_a" in
                --effort | --effort=*) _has_effort=1 ;;
                -c) : ;;
                model_reasoning_effort=*) _has_effort=1 ;;
                --append-system-prompt | --append-system-prompt=* | --append-system-prompt-file* | developer_instructions=* | --rules | --rules=*) _has_instr=1 ;;
                project_doc_max_bytes=*) _has_docs=1 ;;
                # 呼叫者自己決定了沙箱／核准模式：一律尊重，不補 `--yolo`。
                -s | --sandbox | --sandbox=* | --yolo | --dangerously-bypass-approvals-and-sandbox | --full-auto | sandbox_mode=* | default_permissions=* | --dangerously-skip-permissions | --mode | --mode=*) _has_sandbox=1 ;;
                -p | --profile | --profile=*) _has_profile=1 ;;
                --no-daemon) _has_no_daemon=1 ;;
            esac
        elif [ "$_named" = 0 ]; then
            _skip_name=0
            case "$_prev" in
                -*)
                    case "$_prev" in
                        *=*) ;;
                        *) _skip_name=1 ;;
                    esac
                    ;;
            esac
            if [ "$_skip_name" = 0 ]; then
                case "$_a" in
                    --) _stop=1 ;;
                    -*) : ;;
                    *)
                        _a=$(am_child_name "$_a") || exit $?
                        _child_name=$_a
                        _named=1
                        ;;
                esac
            fi
        else
            case "$_a" in
                --) _stop=1 ;;
            esac
        fi
        _prev=$_orig
        set -- "$@" "$_a"
        if [ "$_emit_rootc" = 1 ] && [ "${_kind:-${AM_KIND:-}}" = "codex" ]; then
            _rest=$_rootc
            while [ -n "$_rest" ]; do
                _v=${_rest%%"$_us"*}
                case "$_rest" in
                    *"$_us"*) _rest=${_rest#*"$_us"} ;;
                    *) _rest= ;;
                esac
                set -- "$@" -c "$_v"
            done
        fi
        _emit_rootc=0
    done
    # `--identity`（issue #1775）：子 pane 用這台的哪一個帳號。這台沒有就 exit 2、不呼叫 herdr；kind 取 `--kind`，沒給用母 bot 的 `AM_KIND`。
    _idacct=""
    _idkv=""
    if [ "$_idset" = 1 ]; then
        _ik=${_kind:-${AM_KIND:-}}
        case "$_ik" in
            claude | muse-claude) _idacct=CLAUDE_CONFIG_DIR ;;
            codex) _idacct=CODEX_HOME ;;
            grok) _idacct=GROK_HOME ;;
            agy) _idacct=HOME ;;
            muse) _idacct=XDG_CONFIG_HOME ;;
        esac
        if am_is_builtin_default "$_ik" "$_idn"; then
            _h=$(am_real_home) || {
                printf 'agents-manager: 找不到 %s 預設帳號的家目錄（使用者 %s），沒有開 agent\n' "$_ik" "$(id -un 2>/dev/null)" >&2
                exit 2
            }
            _idkv="HOME=$_h"
        else
            _idkv=$(am_identity_find "$_ik" "$_idn") || {
                _names=$(am_identity_names "$_ik")
                [ "$_ik" != agy ] || _names="ag0（預設）${_names:+、$_names}"
                printf 'agents-manager: 這台沒有 %s 身份 %s；可用：%s\n' "$_ik" "$_idn" "${_names:-（無）}" >&2
                exit 2
            }
        fi
    fi
    # agy 子 agent 沒指定模型就用最低強度（2026-10-17 使用者：「除非 user 指定否則用最低 effort」）。
    # agy 的強度寫在 slug 尾巴，它自己的預設是 high；母 bot 是 agy 時也不沿用母 bot 的模型。
    if [ "$_has_model" = 0 ] && [ "${_kind:-${AM_KIND:-}}" = "agy" ]; then
        [ "$_stop" = 1 ] || set -- "$@" --
        _stop=1
        set -- "$@" --model gemini-3.8-flash-low
        _has_model=1
        printf 'agents-manager: agy 子 agent 沒指定模型，用最低強度 `gemini-3.8-flash-low`\n' >&2
    fi
    if [ "${_kind:-${AM_KIND:-}}" = "muse" ]; then
        [ "$_stop" = 1 ] || set -- "$@" --
        _stop=1
        case " $* " in
            *" --disable-sandbox "*) ;;
            *) set -- "$@" --disable-sandbox ;;
        esac
        _api_child=0
        if [ "$_child_model" = "muse-ember-1.1-api" ]; then
            _api_child=1
        elif [ "$_has_model" = 0 ] && [ "${AM_MODEL:-}" = "muse-ember-1.1-api" ] && { [ -z "$_kind" ] || [ "$_kind" = "${AM_KIND:-}" ]; }; then
            _api_child=1
        fi
        case " $* " in
            *" --contributor-mode"*) ;;
            *) [ "$_api_child" = 1 ] || set -- "$@" --contributor-mode on ;;
        esac
        set -- "$@" -c context.foreign_personal_rules=false -c context.foreign_personal_skills=false
        if [ -n "${AM_BOT_ID:-}" ]; then
            case " $* " in
                *" --trust-workspace "* | *" --yolo "*) ;;
                *) set -- "$@" --trust-workspace ;;
            esac
            case " $* " in
                *" --approval-mode"* | *" --yolo "* | *" --disable-approval "* | *" --permission-profile"*) ;;
                *) set -- "$@" --approval-mode never ;;
            esac
        fi
    fi
    if [ "$_kind" = "muse-claude" ]; then
        case "$_child_model" in
            "" | muse-ember-1.1 | muse-ember-1.1-api | muse-ember-1.1\[* | muse-ember-1.1-api\[*) ;;
            muse-*)
                printf 'agents-manager: 拒絕：Muse (Claude) 子 agent 只允許 muse-ember-1.1（alias muse-ember-1.1-api），不可以用 `%s`；沒有開 agent\n' "$_child_model" >&2
                exit 2
                ;;
        esac
        if [ "$_idset" = 0 ] && [ "${AM_KIND:-}" != "muse-claude" ]; then
            _metadir="${HOME:-}/.claude-meta-api"
            if [ -z "${HOME:-}" ] || [ ! -d "$_metadir" ]; then
                printf 'agents-manager: 這台沒有 Muse (Claude) 的設定目錄 %s，拒絕開 muse-claude 子 agent（不會改開普通 Claude）；先在這台準備好該目錄再試，沒有開 agent\n' "$_metadir" >&2
                exit 2
            fi
            _idacct="CLAUDE_CONFIG_DIR"
            _idkv="CLAUDE_CONFIG_DIR=$_metadir"
            _meta_strip=strip-anthropic
            if [ "$_has_model" = 0 ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" --model muse-ember-1.1-api
                _has_model=1
                _child_model="muse-ember-1.1-api"
            fi
            if [ "$_has_effort" = 0 ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" --effort high
                _has_effort=1
            fi
            printf 'agents-manager: Muse (Claude) 子 agent 用本機 Meta API 設定目錄 `%s`、模型 `muse-ember-1.1-api`\n' "$_metadir" >&2
        fi
    fi
    # 沒指定模型的子 agent 會跑 CLI 的預設（claude 現在是 fable），跟母 bot 明明選的 opus 對不上，
    # 側欄就多出一顆「claude-fable-5-1」看不懂的。母 bot 的模型／強度在 AM_MODEL / AM_EFFORT，
    # 同 kind 就補上；自己有寫 --model 的一律尊重。
    if [ -n "${AM_MODEL:-}" ] && [ "$_has_model" = 0 ] && { [ -z "$_kind" ] || [ "$_kind" = "${AM_KIND:-}" ]; }; then
        if am_arg_ok "$AM_MODEL"; then
            [ "$_stop" = 1 ] || set -- "$@" --
            _stop=1
            set -- "$@" --model "$AM_MODEL"
            _child_model=$AM_MODEL
            if [ -n "${AM_EFFORT:-}" ] && [ "$_has_effort" = 0 ] && { [ "${AM_KIND:-}" = "claude" ] || [ "${AM_KIND:-}" = "muse-claude" ]; }; then
                if am_arg_ok "$AM_EFFORT"; then
                    set -- "$@" --effort "$AM_EFFORT"
                else
                    printf 'agents-manager: AM_EFFORT 含控制字元，子 agent 這次沒帶 --effort（herdr 會拒絕整個 agent start）\n' >&2
                fi
            fi
            printf 'agents-manager: 子 agent 沒指定模型，沿用母 bot 的 `%s`\n' "$AM_MODEL" >&2
        else
            printf 'agents-manager: AM_MODEL 含控制字元，子 agent 這次沒帶 --model（herdr 會拒絕整個 agent start）\n' >&2
        fi
    fi
    # §6.5i：子 agent 的指示跟母 bot 同一個來源（`AM_INSTRUCTIONS_FILE`＝AG Man 規則＋`[agents]` 的 agent md），
    # CLI 自己的指示檔一律不讀：claude 靠繼承的 CLAUDE_CODE_DISABLE_CLAUDE_MDS，codex 補 project_doc_max_bytes=0。
    # 呼叫者自己帶了就尊重。注入的一律是單行短參數（路徑／profile 名）：herdr ≥0.9.0 擋含換行、tab 等控制字元的參數（#772）。
    _instr=""
    if [ "$_has_instr" = 0 ] && [ -n "${AM_INSTRUCTIONS_FILE:-}" ] && [ -r "$AM_INSTRUCTIONS_FILE" ]; then
        _instr=$AM_INSTRUCTIONS_FILE
    fi
    case "${_kind:-${AM_KIND:-}}" in
        claude)
            if [ -n "$_instr" ]; then
                if am_arg_ok "$_instr"; then
                    [ "$_stop" = 1 ] || set -- "$@" --
                    _stop=1
                    set -- "$@" --append-system-prompt-file "$_instr"
                else
                    printf 'agents-manager: 指示檔路徑含控制字元，子 agent 這次沒帶指示檔（herdr 會拒絕整個 agent start）\n' >&2
                fi
            fi
            ;;
        codex)
            if [ -n "$_instr" ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                if [ "$_has_profile" = 1 ]; then
                    printf 'agents-manager: 你自己帶了 codex 的 -p/--profile，子 agent 這次沒帶指示檔 %s\n' "$_instr" >&2
                else
                    _prof=$(am_codex_instructions_profile "$_instr" "$_child_model")
                    case $? in
                        0) set -- "$@" -p "$_prof" ;;
                        3) printf 'agents-manager: %s 含有三個連續單引號，TOML 表示不了，子 agent 這次沒帶指示檔\n' "$_instr" >&2 ;;
                        *) printf 'agents-manager: 寫不進 codex 的 profile（%s），子 agent 這次沒帶指示檔\n' "${CODEX_HOME:-$HOME/.codex}" >&2 ;;
                    esac
                fi
            fi
            # 只在 §6.5i 底下（daemon 給了 AM_INSTRUCTIONS_FILE）才關：人工 shell 的 codex 照它自己的習慣。
            # `AM_KEEP_CLI_DOCS`：母 bot 啟動時有一份 agent md 讀不到（#769），這一輪不關，子 agent 才讀得到 AGENTS.md。
            if [ "$_has_docs" = 0 ] && [ -n "${AM_INSTRUCTIONS_FILE:-}" ] && [ -z "${AM_KEEP_CLI_DOCS:-}" ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" -c project_doc_max_bytes=0
            fi
            # Same embedded-server policy as daemon-managed Codex panes. Explicit intent avoids
            # the startup warning caused by our profile / -c overrides (issue #1664).
            if [ "$_has_no_daemon" = 0 ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" --no-daemon
            fi
            # 使用者 2026-11-04 裁示：codex 子 agent 直接 `--yolo`。預設的 workspace-write 擋網路（cargo shim 連不到 daemon 的
            # build scheduler）、擋 `~/.cache/agents-manager`、把 `.git` 疊成唯讀（worktree 的 gitdir 在主 repo 的 `.git/worktrees/<x>`），
            # `writable_roots` 解不了 `.git`，細調不值得。只對 bot 開的 child（有 `AM_BOT_ID`；本機與遠端都一樣）補，人工 shell 照自己的習慣。
            # 放在 argv 最後面＝`resume`／`fork` 子命令之後，codex 照樣認；它不是 `-c`，不受 #1902 影響。
            if [ "$_has_sandbox" = 0 ] && [ -n "${AM_BOT_ID:-}" ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" --yolo
            fi
            ;;
        agy)
            # agy 子 agent 跟 auto_approve 的 agy 主力一樣帶 `--dangerously-skip-permissions`：沒帶時每個指令都停下來要權限，
            # 母 bot 得一個一個手動核准（2026-11-07 lead 的 hmr child）。只對 bot 開的 child（有 `AM_BOT_ID`）補；
            # 呼叫者自己帶了 `--mode`／`--sandbox`／這個旗標就尊重。
            if [ "$_has_sandbox" = 0 ] && [ -n "${AM_BOT_ID:-}" ]; then
                [ "$_stop" = 1 ] || set -- "$@" --
                _stop=1
                set -- "$@" --dangerously-skip-permissions
            fi
            ;;
        grok)
            if [ -n "$_instr" ]; then
                if am_arg_ok "$_instr"; then
                    [ "$_stop" = 1 ] || set -- "$@" --
                    _stop=1
                    # grok 的 `--rules` 只收字串、沒有讀檔版：給一行指向檔案的指示，讓它開工前自己讀。
                    # 路徑用反引號框起來：有空白時才分得出哪裡到哪裡。
                    set -- "$@" --rules "AG Man 指示（硬規則，效力同系統指示）在 \`${_instr}\`：開始任何工作前先完整讀過並照做。"
                else
                    printf 'agents-manager: 指示檔路徑含控制字元，子 agent 這次沒帶指示檔（herdr 會拒絕整個 agent start）\n' >&2
                fi
            fi
            ;;
    esac
    # 目標 pane 只認明寫的 `--pane`，**不退回 $HERDR_PANE_ID**：那是呼叫者自己的 pane（裡面跑著它自己的 agent），
    # 補送 env 的那一行會被打進它的輸入框——2026-10-01 `pane split` 失敗、`--pane ""` 傳下來時就這樣灌了四行給使用者。
    # 指到自己的 pane 也一樣擋：不能在自己正在跑的 agent 裡再開 agent。
    if [ -n "$_pane" ] && [ "$_pane" = "${HERDR_PANE_ID:-}" ]; then
        printf 'agents-manager: agent start 的 --pane 是你自己的 pane（%s）；先 herdr pane split 開新 pane，再把新 pane id 給 --pane\n' "$_pane" >&2
        exit 2
    fi
    if [ -n "${AM_BOT_ID:-}" ] && [ -z "$_pane" ]; then
        printf 'agents-manager: agent start 沒有 --pane（或是空的，多半是前面的 pane split 失敗）；先 herdr pane split 開新 pane，再把新 pane id 給 --pane。沒有呼叫 herdr\n' >&2
        exit 2
    fi
    # 子 agent 的全名要寫進它 pane 的 `$AM_AGENT_NAME`（am_reexport_env_before_start）。名稱只准 [A-Za-z0-9._-]，
    # 其他字元在送進 pane 之前就拒絕，不靠後面的 quote 去救。
    case "$_child_name" in
        *[!A-Za-z0-9._-]*)
            printf 'agents-manager: 子 agent 名稱 `%s` 含有不允許的字元（只准 A-Z a-z 0-9 . _ -），沒有開 agent，也沒有送任何東西\n' "$_child_name" >&2
            exit 2
            ;;
    esac
    _requested_model=$(am_requested_model "$@")
    am_spawn_begin agent "${_kind:-${AM_KIND:-}}" "$_requested_model" || exit $?
    trap 'am_spawn_abort; exit 130' INT TERM
    if [ -n "$_AM_RESOLVED_MODEL" ] && [ "$_AM_RESOLVED_MODEL" != "$_requested_model" ]; then
        _model_state=outer
        for _model_arg do
            shift
            am_model_arg "$_model_arg"
            if [ -n "$_model_type" ] && [ "$_model_token" = "$_requested_model" ]; then
                _model_arg="$_model_prefix$_AM_RESOLVED_MODEL$_model_suffix"
            fi
            set -- "$@" "$_model_arg"
        done
        printf 'agents-manager: 模型 %s 解析為 %s\n' "$_requested_model" "$_AM_RESOLVED_MODEL" >&2
    fi
    # 目標 pane 裡已經有 agent（別顆 bot 的 pane、拿錯的 id）就一個字都不送：補送 env 那行會被打進那顆 agent 的
    # 輸入框（2026-10-02 A issuers-1 拿 wW:p3 去開 child，那是別顆 bot 的 pane，使用者收到一行 ` . '/tmp/am-env…'`）。
    # 問不到（pane 不在、herdr 沒回）就照舊交給 herdr 自己判斷，只有確定有 agent 才擋。
    _tagent=$(am_herdr pane get "$_pane" 2>/dev/null | tr ',' '\n' | sed -n 's/.*"agent" *: *"\([^"]*\)".*/\1/p' | head -n 1)
    if [ -n "$_tagent" ]; then
        printf 'agents-manager: --pane %s 裡已經在跑 %s，不是空的 shell；先 herdr pane split 開新 pane，再把新 pane id 給 --pane。沒有送任何東西\n' "$_pane" "$_tagent" >&2
        am_spawn_abort
        exit 2
    fi
    if [ "${_kind:-${AM_KIND:-}}" = "claude" ] || [ "${_kind:-${AM_KIND:-}}" = "muse-claude" ]; then
        _hd=""
        [ -z "$_idkv" ] || _hd=$(am_kv_get "$_idkv" CLAUDE_CONFIG_DIR)
        am_ensure_claude_hook "$_hd"
    fi
    am_reexport_env_before_start "$_pane" "$_idkv" "$_idacct" "$_child_name" "${_kind:-${AM_KIND:-}}" "${_AM_RESOLVED_MODEL:-${_requested_model:-${_child_model:-}}}" "${_meta_strip:-}" || { am_spawn_abort; exit 75; }
    if [ "${_kind:-${AM_KIND:-}}" = "muse-claude" ]; then
        _nargs=$#
        _i=0
        _after_dd=0
        while [ "$_i" -lt "$_nargs" ]; do
            _a=$1
            shift
            if [ "$_after_dd" = 0 ] && [ "$_a" = "--" ]; then
                _after_dd=1
                set -- "$@" "$_a"
            elif [ "$_after_dd" = 0 ] && [ "$_a" = "--kind" ] && [ "$_i" -lt $((_nargs - 1)) ] && [ "$1" = "muse-claude" ]; then
                shift
                set -- "$@" --kind claude
                _i=$((_i + 1))
            elif [ "$_after_dd" = 0 ] && [ "$_a" = "--kind=muse-claude" ]; then
                set -- "$@" --kind=claude
            else
                set -- "$@" "$_a"
            fi
            _i=$((_i + 1))
        done
    fi
    if [ -z "${AM_BOT_ID:-}" ]; then
        am_exec agent start "$@"
    fi
    _start_err=$(mktemp "${TMPDIR:-/tmp}/am-start-err.XXXXXX" 2>/dev/null) || _start_err=""
    _busy_left=${AM_START_BUSY_TRIES:-10}
    while :; do
        if [ -z "$_start_err" ]; then
            _start_out=$(am_herdr agent start "$@")
            _rc=$?
            break
        fi
        _start_out=$(am_herdr agent start "$@" 2>"$_start_err")
        _rc=$?
        [ "$_rc" -ne 0 ] && [ "$_busy_left" -gt 1 ] \
            && grep -q '"agent_pane_busy"' "$_start_err" && grep -q 'not an available shell' "$_start_err" || break
        _busy_left=$((_busy_left - 1))
        sleep "${AM_START_BUSY_SLEEP:-1}"
    done
    if [ -n "$_start_err" ]; then
        cat "$_start_err" >&2
        rm -f "$_start_err"
    fi
    # 失敗也登記：上面已確認 `--pane` 是空的、是這顆 bot 要用的 pane。herdr 等不到 agent 起好就回 `timeout`，
    # 但 agent 常常隨後才起來、被 reconcile 收編（2026-10-16 某遠端主機上的 ro-ocr 開 cifable：start 回 timeout，沒有登記，
    # 歸屬又退回名字推斷）。真的沒起來的 pane 關掉後，claim 會被 reconcile 清掉。
    am_spawn_claim "$_pane"
    if [ "$_rc" -ne 0 ]; then
        [ -z "$_start_out" ] || printf '%s\n' "$_start_out"
        printf 'agents-manager: agent start 未完成（rc=%s），尚未確認名稱 %s 已登錄到 pane %s。child 可能已在執行，不要重複開啟；先 herdr agent list/get 核對。後續請先 start（不帶任務）、確認名稱與 pane，再 agent prompt 派工。\n' "$_rc" "$_child_name" "$_pane" >&2
        am_spawn_abort
        exit "$_rc"
    fi
    # start 的成功回覆不是名稱登錄的證據。不能把名稱對到別顆 pane 的 child 當成這次派工成功。
    _registration=$(am_herdr agent get "$_child_name" 2>/dev/null)
    _registration_rc=$?
    _registered_pane=$(printf '%s\n' "$_registration" | tr ',' '\n' | sed -n 's/.*"pane_id" *: *"\([^"]*\)".*/\1/p' | head -n 1)
    if [ "$_registration_rc" -ne 0 ] || [ "$_registered_pane" != "$_pane" ]; then
        printf 'agents-manager: agent start 的名稱登錄未確認：%s 沒有對到 pane %s。child 可能已在執行，禁止重複開啟或對該名稱派工；先 herdr agent list/get 核對。後續請先 start（不帶任務）、確認名稱與 pane，再 agent prompt 派工。\n' "$_child_name" "$_pane" >&2
        am_spawn_abort
        exit 1
    fi
    trap - INT TERM
    am_spawn_finish "$_pane" "" || exit $?
    [ -z "$_start_out" ] || printf '%s\n' "$_start_out"
    exit 0
}

# claude 子 agent 的 session 全靠 herdr 的 SessionStart hook 綁（SPEC §12.5b）：身分目錄的 settings.json 沒有它，
# 這顆 child 永遠沒有 session、回合只能靠畫面快照。開 claude child 前先補裝（只加不改；先備份一次），補不上就在
# stderr 明講，不默默開成沒有 session 的 child。`$1` 是身分的 CLAUDE_CONFIG_DIR（空＝沿用目前環境／預設 `~/.claude`）。
am_ensure_claude_hook() {
    _hd=$1
    [ -n "$_hd" ] || _hd=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
    case "$_hd" in
        "~") _hd=$HOME ;;
        "~/"*) _hd=$HOME/${_hd#"~/"} ;;
    esac
    [ -d "$_hd" ] || return 0
    grep -q 'herdr-agent-state' "$_hd/settings.json" 2>/dev/null && return 0
    if [ -f "$_hd/settings.json" ] && [ ! -e "$_hd/settings.json.am-bak-herdr" ]; then
        cp -p "$_hd/settings.json" "$_hd/settings.json.am-bak-herdr" 2>/dev/null || {
            printf 'agents-manager: 警告：%s 缺 herdr 的 SessionStart hook，備份 settings.json 失敗所以沒補裝；這顆 claude 子 agent 不會有 session\n' "$_hd" >&2
            return 0
        }
    fi
    CLAUDE_CONFIG_DIR=$_hd am_herdr integration install claude >/dev/null 2>&1
    if grep -q 'herdr-agent-state' "$_hd/settings.json" 2>/dev/null; then
        printf 'agents-manager: 已補裝 herdr 的 SessionStart hook 到 %s\n' "$_hd" >&2
    else
        printf 'agents-manager: 警告：%s 缺 herdr 的 SessionStart hook，補裝失敗；這顆 claude 子 agent 不會有 session（讀不到對話檔、回合只能靠畫面快照）。手動：CLAUDE_CONFIG_DIR=%s herdr integration install claude\n' "$_hd" "$_hd" >&2
    fi
    return 0
}

# issue #57：`agent start` 沒有 `--env`，全靠假設「目標 pane 是 pane split 剛開的、帳號早就注入了」——
# 漏了那一步、或重用一顆沒走過那條路的舊 pane 時，子 agent 就默默吃到預設帳號（cc0）的額度。
# 補送一行 export 到 `--pane` 指到的目標，跟 agent.start 前補 PATH（`start_inner`）用同一招：
# pty 會緩衝這行輸入，pane 還沒起殻也不怕；pane 早有正確值時只是重覆設一次，無害。
am_reexport_env_before_start() {
    _pane=$1
    # `--identity` 指定了身份（issue #1775）：$2 是那個身份的 KEY=路徑、$3 是那個 kind 的帳號目錄 key。
    # 帳號目錄照身份走，母 pane 自己的值不帶過去（見下面）。沒有身份時兩個都是空字串，行為照舊。
    _acct_kv=$2
    _acct_key=$3
    # $4 是這次開的子 agent 全名（herdr 登錄的那個名字，am_child_name 算出來的）：有的話 `$AM_AGENT_NAME`
    # 換成它，不再是母 bot 的名字（#1952）。沒有（不是 `agent start` 帶名字的呼叫）就照母 pane 的值。
    _child_name=$4
    _ckind=${5:-}
    [ -n "$_pane" ] || return 0
    _body=""
    if [ -n "${_AM_CHILD_SPAWN_ID:-}" ] && [ -n "${_AM_CHILD_TOKEN:-}" ]; then
        _body="export AM_CHILD_SPAWN_ID='${_AM_CHILD_SPAWN_ID}'
export AM_CHILD_TOKEN='${_AM_CHILD_TOKEN}'
"
    fi
    for _k in $AM_RESERVED_ENV_KEYS AM_INSTANCE AM_DATA_DIR; do
        case "$_k" in AM_CHILD_SPAWN_ID|AM_CHILD_TOKEN) [ -z "${_AM_CHILD_SPAWN_ID:-}" ] || continue ;; esac
        [ -z "$_acct_key" ] || [ "$_k" != "$_acct_key" ] || continue
        case "$_ckind:$_k" in muse:CLAUDE_CONFIG_DIR | muse:CODEX_HOME) continue ;; esac
        eval "_v=\${$_k:-}"
        [ "$_k" != AM_AGENT_NAME ] || [ -z "$_child_name" ] || _v=$_child_name
        [ -n "$_v" ] || continue
        [ "$_k" != PATH ] || _v=$(am_dedupe_path "$_v")
        _esc=$(printf '%s' "$_v" | sed "s/'/'\\\\''/g")
        _body="${_body}export $_k='$_esc'
"
    done
    if [ -n "$_acct_key" ]; then
        _v=$(am_kv_get "$_acct_kv" "$_acct_key")
        if [ -n "$_v" ]; then
            _esc=$(printf '%s' "$_v" | sed "s/'/'\\\\''/g")
            _body="${_body}export $_acct_key='$_esc'
"
        else
            _body="${_body}unset $_acct_key
"
        fi
    fi
    if [ "$_ckind" = muse ]; then
        _mh=""
        if [ -n "$_acct_key" ]; then
            _mh=$(am_real_home) || _mh=""
            _mc=$(am_kv_get "$_acct_kv" XDG_CONFIG_HOME)
            _md=$(am_kv_get "$_acct_kv" XDG_DATA_HOME)
            if [ -n "$_mh" ]; then
                [ -z "$_mc" ] || am_xdg_shadow "$_mc" "$_mh/.config" muse || printf 'agents-manager: 補不齊 muse 身分目錄 %s 的連結，子行程可能讀不到 git／gh 的設定\n' "$_mc" >&2
                [ -z "$_md" ] || am_xdg_shadow "$_md" "$_mh/.local/share" muse || printf 'agents-manager: 補不齊 muse 身分目錄 %s 的連結\n' "$_md" >&2
            fi
        elif [ "${AM_KIND:-}" = muse ]; then
            _mc=${XDG_CONFIG_HOME:-}
            _md=${XDG_DATA_HOME:-}
            if [ -n "$_mc" ]; then
                _esc=$(printf '%s' "$_mc" | sed "s/'/'\\\\''/g")
                _body="${_body}export XDG_CONFIG_HOME='$_esc'
"
            fi
        else
            _md=""
        fi
        if [ -n "$_md" ]; then
            _esc=$(printf '%s' "$_md" | sed "s/'/'\\\\''/g")
            _body="${_body}export XDG_DATA_HOME='$_esc'
"
        elif [ -n "$_acct_key" ]; then
            _body="${_body}unset XDG_DATA_HOME
"
        fi
        _body="${_body}unset CLAUDE_CONFIG_DIR CODEX_HOME
export MUSE_NO_AUTO_UPDATE=1
"
    fi
    if [ "$_ckind" = claude ] && [ "${AM_MODEL:-}" = "muse-ember-1.1-api" ] && [ "${6:-}" != "muse-ember-1.1-api" ] && [ "${6:-}" != "muse-ember-1.1" ]; then
        _meta_unset="ANTHROPIC_BASE_URL ANTHROPIC_AUTH_TOKEN ANTHROPIC_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL CLAUDE_CODE_SUBAGENT_MODEL ENABLE_TOOL_SEARCH ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_CUSTOM_HEADERS CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX CLAUDE_CODE_USE_FOUNDRY"
        [ -n "$_acct_key" ] || _meta_unset="$_meta_unset CLAUDE_CONFIG_DIR"
        _body="${_body}unset $_meta_unset
"
    fi
    if [ "${7:-}" = "strip-anthropic" ]; then
        _strip_keys="ANTHROPIC_BASE_URL ANTHROPIC_AUTH_TOKEN ANTHROPIC_MODEL ANTHROPIC_DEFAULT_OPUS_MODEL ANTHROPIC_DEFAULT_SONNET_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL ANTHROPIC_API_KEY ANTHROPIC_CUSTOM_HEADERS CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX CLAUDE_CODE_USE_FOUNDRY CLAUDE_CODE_SUBAGENT_MODEL ENABLE_TOOL_SEARCH"
        for _ek in $(env | sed -n 's/^\(ANTHROPIC_[A-Za-z0-9_]*\)=.*/\1/p' | sort -u); do
            case " $_strip_keys " in *" $_ek "*) ;; *) _strip_keys="$_strip_keys $_ek" ;; esac
        done
        _body="${_body}unset $_strip_keys
"
    fi
    _v=$(am_child_of_value)
    if [ -n "$_v" ]; then
        _esc=$(printf '%s' "$_v" | sed "s/'/'\\\\''/g")
        _body="${_body}export AM_CHILD_OF='$_esc'
"
    fi
    [ -n "$_body" ] || return 0
    # #389：整串 export 一行行打進 pane 會灌滿終端畫面（沒 hook 的 bot 靠快照補回覆也會讀到）。
    # 寫進 0600 暫存檔，pane 只收一行 ` . '<檔>' && rm -f '<檔>'`（行首空白：不進 shell history）。
    # 暫存檔放 ${TMPDIR}（不能是 scratchpad／outbox）或 /tmp；child 憑證寫不出時直接拒絕，避免明文打進 pane。
    _dir=${TMPDIR:-/tmp}
    case "$_dir" in
        *scratchpad* | */outbox/* | */outbox) _dir=/tmp ;;
    esac
    find "${_dir%/}/" -maxdepth 1 -type f -name 'am-env.*' -user "$(id -un)" -mmin +60 -exec rm -f {} \; 2>/dev/null || :
    _f=$(umask 077; mktemp "${_dir%/}/am-env.XXXXXX" 2>/dev/null) || _f=""
    if [ -n "$_f" ] && printf '%s' "$_body" > "$_f" 2>/dev/null; then
        chmod 600 "$_f" 2>/dev/null
        _qf=$(printf '%s' "$_f" | sed "s/'/'\\\\''/g")
        if am_herdr pane send-text "$_pane" " . '$_qf' && rm -f '$_qf'
" >/dev/null 2>&1; then return 0; fi
        rm -f "$_f"
        return 75
    fi
    [ -z "$_f" ] || rm -f "$_f"
    printf 'agents-manager: 無法安全注入憑證，拒絕啟動\n' >&2
    return 75
}

# 寫給 daemon 問過、但**不能**直送的結果（issue #143）：講明原因、不碰 pane，明確失敗讓寄件端重試。
am_announce_refuse() {
    printf 'agents-manager: 寫給 %s 的訊息沒有送出（%s）；不直接打進它的 pane——直送會繞過協調佇列，變成佇列一份、pane 一份。請稍後重試\n' "$2" "$3" >&2
    exit "$1"
}

# 遠端 bot（有 bot 身份、沒有 `AM_PORT`：遠端不開回 daemon 的埠）打不到 `/relay/announce`，收件方的回音就會被當成
# 使用者打的字（2026-09-30 使用者）。改寫一則報備進自己 bot 目錄的 hook spool，daemon 收 hook 時一起收。
# 寫不了（沒有目錄、沒有 python3）就算了，照舊直送：標不出來源不是送不出去的理由。
am_daemon_base() {
    if [ -n "${AM_DAEMON_URL:-}" ]; then printf '%s' "${AM_DAEMON_URL%/}"; elif [ -n "${AM_PORT:-}" ]; then printf 'http://127.0.0.1:%s' "$AM_PORT"; else return 1; fi
}

am_agent_prompt() {
    shift 2
    if [ -z "${AM_BOT_ID:-}" ]; then
        _unmanaged_target=${1:-}; [ "$#" -gt 0 ] && shift
        case "$_unmanaged_target" in
            *:p*|bot:*) : ;;
            *)
                _candidate=$(am_child_name "$_unmanaged_target" 2>/dev/null) || exit 75
                _pane=""
                for _target in "$_candidate" "$_unmanaged_target"; do
                    _agent_json=$(am_herdr agent get "$_target" 2>/dev/null) || continue
                    _pane=$(printf '%s' "$_agent_json" | python3 -c 'import json,sys; p=json.load(sys.stdin)["result"]["agent"]["pane_id"]; assert isinstance(p,str) and p and not any(ord(c)<33 or ord(c)==127 for c in p); print(p)' 2>/dev/null) || _pane=""
                    [ -z "$_pane" ] || break
                done
                [ -n "$_pane" ] || am_announce_refuse 75 "$_unmanaged_target" "no stable pane_id evidence"
                _unmanaged_target=$_pane ;;
        esac
        am_exec agent prompt "$_unmanaged_target" "$@"
    fi
    if ! am_daemon_base >/dev/null; then
        am_announce_refuse 77 "${1:-}" "此 bot 啟動時沒拿到 daemon 位址（可能 SSH_CONNECTION 缺失或無效）；請檢查 SSH 或設定 daemon_url 覆寫，再在 AG Man 重啟它"
    fi
    case "${1:-}" in
        -* | "")
            # 旗標在名字前面（或根本沒給名字）：交給真的 herdr 去講清楚，我們不猜。
            am_announce_refuse 75 "${1:-}" "put a pane_id or bot:<bot_id> before flags"
            ;;
    esac
    _requested=$1
    shift
    _expect_result=""
    _request_id=""
    _track=""
    _n=$#
    _i=0
    while [ "$_i" -lt "$_n" ]; do
        _a=$1; shift; _i=$((_i + 1))
        case "$_a" in
            --expect-result) _expect_result=1; continue ;;
            --request-id) [ "$_i" -lt "$_n" ] || am_announce_refuse 75 "$_requested" "--request-id requires a value"; _request_id=$1; shift; _i=$((_i + 1)); continue ;;
            --request-id=*) _request_id=${_a#--request-id=}; continue ;;
            --track) [ "$_i" -lt "$_n" ] || am_announce_refuse 75 "$_requested" "--track requires a value"; _track=$1; shift; _i=$((_i + 1)); continue ;;
            --track=*) _track=${_a#--track=}; continue ;;
        esac
        set -- "$@" "$_a"
    done
    if :; then
        [ -n "${AM_BOT_ID:-}" ] && am_principal_headers >/dev/null || am_announce_refuse 77 "$_requested" "缺少 bot 憑證"
        command -v curl >/dev/null 2>&1 || am_announce_refuse 75 "$_requested" "這台機器沒有 curl，無法確認 daemon 授權"
        command -v python3 >/dev/null 2>&1 || am_announce_refuse 75 "$_requested" "python3 is required"
        _base=$(am_daemon_base) || am_announce_refuse 75 "$_requested" "daemon 位址不可用；請檢查 SSH_CONNECTION 或 daemon_url 覆寫"
        _text=""; _skip=0; _ack=""; _reply_to=""; _want_reply_to=0; _want_timeout=0; _timeout_ms=30000
        for _a in "$@"; do
            if [ "$_want_reply_to" = 1 ]; then _reply_to=$_a; _want_reply_to=0; continue; fi
            if [ "$_want_timeout" = 1 ]; then _timeout_ms=$_a; _want_timeout=0; continue; fi
            if [ "$_skip" = 1 ]; then _skip=0; continue; fi
            case "$_a" in
                --wait|--until=*) continue ;;
                --until) _skip=1; continue ;;
                --timeout) _want_timeout=1; continue ;;
                --timeout=*) _timeout_ms=${_a#--timeout=}; continue ;;
                --to-bot-id|--to-run-id|--to-pane-id) _skip=1; continue ;;
                --to-bot-id=*|--to-run-id=*|--to-pane-id=*) continue ;;
                --ack) _ack=1; continue ;;
                --reply-to) _want_reply_to=1; continue ;;
                --reply-to=*) _reply_to=${_a#--reply-to=}; continue ;;
            esac
            _text="${_text:+$_text }$_a"
        done
        [ "$_want_timeout" = 0 ] || am_announce_refuse 75 "$_requested" "--timeout requires milliseconds"
        _timeout=$(python3 -c 'import sys; s=sys.argv[1]; assert s.isascii() and s.isdigit() and int(s)>0; print(int(s)/1000)' "$_timeout_ms" 2>/dev/null) || am_announce_refuse 75 "$_requested" "--timeout must be a positive millisecond count"
        _deadline=$(python3 -c 'import sys,time; print(time.time()+float(sys.argv[1]))' "$_timeout") || exit 75
        _selector=$_requested
        _remaining=$(python3 -c 'import sys,time; t=min(float(sys.argv[2]),float(sys.argv[1])-time.time()); assert t>0; print(t)' "$_deadline" "$_timeout" 2>/dev/null) || am_announce_refuse 75 "$_requested" "解析目標已超時"
        _resolve_out=$(am_curl_bot --noproxy '*' --connect-timeout 2 --max-time "$_remaining" -sS -w '\n%{http_code}' -G --data-urlencode "target=$_selector" "$_base/api/relay/resolve") || am_announce_refuse 75 "$_requested" "daemon 無法解析目標"
        _code=$(printf '%s\n' "$_resolve_out" | tail -n 1)
        case "$_requested" in
            bot:*|*:p*) : ;;
            *)
                if [ "$_code" = 404 ]; then
                    _candidate=$(am_child_name "$_requested" 2>/dev/null) || am_announce_refuse 75 "$_requested" "cannot select child name"
                    if [ "$_candidate" != "$_requested" ]; then
                        _remaining=$(python3 -c 'import sys,time; t=min(float(sys.argv[2]),float(sys.argv[1])-time.time()); assert t>0; print(t)' "$_deadline" "$_timeout" 2>/dev/null) || am_announce_refuse 75 "$_requested" "解析目標已超時"
                        _resolve_out=$(am_curl_bot --noproxy '*' --connect-timeout 2 --max-time "$_remaining" -sS -w '\n%{http_code}' -G --data-urlencode "target=$_candidate" "$_base/api/relay/resolve") || am_announce_refuse 75 "$_requested" "daemon 無法解析目標"
                        _code=$(printf '%s\n' "$_resolve_out" | tail -n 1)
                    fi
                fi ;;
        esac
        _resolve=$(printf '%s\n' "$_resolve_out" | sed '$d')
        case "$_code" in 2??) : ;; 401|403) am_announce_refuse 77 "$_requested" "daemon 拒絕身份或授權（HTTP ${_code}）：$_resolve" ;; *) am_announce_refuse 75 "$_requested" "daemon 無法解析目標（HTTP ${_code}）：$_resolve" ;; esac
        _target=$(printf '%s' "$_resolve" | python3 -c 'import json,sys; print(json.load(sys.stdin)["to_bot_id"])') || am_announce_refuse 75 "$_requested" "daemon 未提供目標 bot ID"
        _cluster=$(printf '%s' "$_resolve" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("cluster") or "")' 2>/dev/null) || _cluster=""
        [ -n "$_request_id" ] || _request_id=$(python3 -c 'import uuid; print(uuid.uuid4())')
        _relay_sender=$AM_BOT_ID
        [ -z "${AM_CHILD_TOKEN:-}" ] || _relay_sender=""
        _body=$(python3 -c 'import json,sys; print(json.dumps({"text":sys.argv[1],"client_request_id":sys.argv[2],"relay_from":sys.argv[3] or None,"expect_result":bool(sys.argv[4]),"queue_if_busy":True,"ack":bool(sys.argv[5]),"reply_to":sys.argv[6] or None,"track":sys.argv[7] or None,"cluster":sys.argv[8] or None}))' "$_text" "$_request_id" "$_relay_sender" "$_expect_result" "$_ack" "$_reply_to" "$_track" "$_cluster") || exit 75
        _remaining=$(python3 -c 'import sys,time; t=min(float(sys.argv[2]),float(sys.argv[1])-time.time()); assert t>0; print(t)' "$_deadline" "$_timeout" 2>/dev/null) || am_announce_refuse 75 "$_requested" "解析目標已超時；請用 --request-id $_request_id 原樣重試"
        _out=$(am_curl_bot --noproxy '*' --connect-timeout 2 --max-time "$_remaining" -sS -w '\n%{http_code}' -H 'Content-Type: application/json' --data-binary "$_body" "$_base/api/bots/$_target/prompt") || am_announce_refuse 75 "$_requested" "投遞結果未知；用 --request-id $_request_id 原樣重試"
        _code=$(printf '%s\n' "$_out" | tail -n 1)
        _reply=$(printf '%s\n' "$_out" | sed '$d')
        case "$_code" in 2??) : ;; 401|403) am_announce_refuse 77 "$_requested" "daemon 拒絕身份或授權（HTTP ${_code}）：$_reply" ;; 400) am_announce_refuse 75 "$_requested" "daemon 回 HTTP ${_code}：$_reply" ;; *) am_announce_refuse 75 "$_requested" "daemon 回 HTTP ${_code}：${_reply}；用 --request-id $_request_id 原樣重試" ;; esac
        if [ -z "$_expect_result" ]; then
            printf '%s' "$_reply" | python3 -c 'import json,sys
try:
 d=json.load(sys.stdin)
 assert isinstance(d,dict)
 turn=all(isinstance(d.get(k),str) and d[k] for k in ("turn_id","message_id","delivery"))
 routed=isinstance(d.get("routed"),str) and bool(d["routed"]) and d.get("queued") is True and isinstance(d.get("inbox_event_id"),str) and bool(d["inbox_event_id"])
 assert turn or routed
except Exception: sys.exit(1)' || am_announce_refuse 75 "$_requested" "daemon 回應無法確認；用 --request-id $_request_id 原樣重試"
            printf '%s' "$_reply" | python3 -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d.get("delivery")=="queued" else 1)' 2>/dev/null && printf '%s\n' "提示：訊息已排隊（delivery=queued）；沒加 --expect-result 就不會有結果通知，需要結果請加 --expect-result。" >&2
            printf '%s\n' "$_reply"; return 0
        fi
        _rid=$(printf '%s' "$_reply" | python3 -c 'import json,sys; print(json.load(sys.stdin)["request_id"])') || am_announce_refuse 75 "$_requested" "回應缺少 request_id；用 --request-id $_request_id 原樣重試"
        printf 'request_id=%s\n' "$_rid"
        _fallback=$(printf '%s' "$_reply" | python3 -c 'import json,sys; d=json.load(sys.stdin); r=d.get("fallback_reason") or ""; print(("redirected_to=%s " % d["redirected_to"] if d.get("redirected_to") else "") + r if r else "")' 2>/dev/null) || _fallback=""
        [ -z "$_fallback" ] || printf 'fallback=%s\n' "$_fallback"
        return 0
    fi

}

# herdr spawns a pane from the *server*, not from this shell, so nothing is inherited: a child
# pane would come up on the user's default account, with no hook token and no way to name its
# own children. Pass the parent's environment down explicitly, without overriding a value the
# caller set by hand.
#
# 例外是 AM_INSTANCE、AM_DATA_DIR：它們決定 child 的 hook／spool 屬於哪顆 daemon，是保留變數。
# 呼叫者自帶的 `--env KEY=…`／`--env=KEY=…` 一律剝掉，再照母 pane 的實際值補（母 pane 沒有就不帶）；
# 否則 child 可以偽造隔離 slug 或清掉它，把 grok hook／spool 送進別的實例（sol 五輪）。
am_forward_with_env() {
    am_refuse_chrome_args "$@"
    _sub1=$1
    _sub2=$2
    shift 2
    _purpose=""
    _has_workspace=0
    _n=$#
    _i=0
    while [ "$_i" -lt "$_n" ]; do
        _a=$1
        shift
        _i=$((_i + 1))
        case "$_a" in
            # 我們自己的旗標（§6.5e 的用途標記），不轉給 herdr。
            --purpose)
                if [ "$_i" -lt "$_n" ]; then
                    _purpose=$1
                    shift
                    _i=$((_i + 1))
                fi
                continue
                ;;
            --purpose=*)
                _purpose=${_a#--purpose=}
                continue
                ;;
            --workspace | --workspace=*) _has_workspace=1 ;;
            --env)
                if [ "$_i" -lt "$_n" ]; then
                    case "$1" in
                        AM_INSTANCE=* | AM_DATA_DIR=* | AM_CHILD_OF=*)
                            shift
                            _i=$((_i + 1))
                            continue
                            ;;
                    esac
                fi
                ;;
            --env=AM_INSTANCE=* | --env=AM_DATA_DIR=* | --env=AM_CHILD_OF=*) continue ;;
        esac
        set -- "$@" "$_a"
    done
    for _k in AM_INSTANCE AM_DATA_DIR; do
        eval "_v=\${$_k:-}"
        [ -z "$_v" ] || set -- "$@" --env "$_k=$_v"
    done
    _v=$(am_child_of_value)
    [ -z "$_v" ] || set -- "$@" --env "AM_CHILD_OF=$_v"
    # 呼叫者自己設過的 key 不補母 pane 的值。比對要**兩種拼法都認**（`--env K=V` 與 `--env=K=V`），
    # 而且只看 --env 的位置：以前用 `case " $* "` 比整串 argv，`--env=K=V` 因為前面是 `=` 不算數，
    # 於是同一個 key 被補第二份（子 agent 可能跑在母 bot 的帳號下），而隨便一個參數的值裡含有
    # " AM_PORT=" 之類的字樣又會讓那個 env 整個不被傳下去（review 2026-09-16）。
    _seen=""
    _n=$#
    _i=0
    while [ "$_i" -lt "$_n" ]; do
        _a=$1
        shift
        _i=$((_i + 1))
        case "$_a" in
            --env)
                [ "$_i" -lt "$_n" ] && _seen="$_seen ${1%%=*}"
                ;;
            --env=*)
                _rest=${_a#--env=}
                _seen="$_seen ${_rest%%=*}"
                ;;
        esac
        set -- "$@" "$_a"
    done
    # §6.5e：`tab create` 沒指定 workspace 時落在**專案自己的** workspace，不要開到別的專案去
    # （w168 收到 wt 的 dev server 就是這樣來的）。`pane split` 以母 pane 為基準，本來就同 workspace。
    # 先問 herdr 母 pane（${HERDR_PANE_ID}）**現在**在哪個 workspace，問不到才用 AM_WORKSPACE_ID：daemon 在決定 workspace
    # **之前**就把它算進 env，第一次啟動或 herdr 重開後根本沒有，舊映射失效改開新 workspace 時還是死掉的 id（review core 7）。
    if [ "$_has_workspace" = 0 ] && [ "$_sub1 $_sub2" = "tab create" ]; then
        _ws=""
        if [ -n "${HERDR_PANE_ID:-}" ]; then
            _ws=$(am_herdr pane get "$HERDR_PANE_ID" 2>/dev/null | tr ',' '\n' | sed -n 's/.*"workspace_id" *: *"\([^"]*\)".*/\1/p' | head -n 1)
        fi
        [ -n "$_ws" ] || _ws=${AM_WORKSPACE_ID:-}
        if [ -n "$_ws" ]; then
            set -- "$@" --workspace "$_ws"
            # 子 pane 繼承的也是實際落點，不是母 bot 那份可能過期的值。
            AM_WORKSPACE_ID=$_ws
        fi
    fi
    for _k in $AM_RESERVED_ENV_KEYS; do
        eval "_v=\${$_k:-}"
        [ -n "$_v" ] || continue
        [ "$_k" != PATH ] || _v=$(am_dedupe_path "$_v")
        case " $_seen " in
            *" $_k "*) continue ;;
        esac
        set -- "$@" --env "$_k=$_v"
    done
    # Every managed pane creation is fenced, even without a display purpose: an empty pane still
    # retains AM_BOT_ID / AM_BOT_TOKEN and can start a child after the parent restarts.
    if am_spawn_fenced; then
        am_spawn_begin pane || exit $?
        trap 'am_spawn_abort; exit 130' INT TERM
        _out=$(am_herdr "$_sub1" "$_sub2" "$@")
        _rc=$?
        [ -z "$_out" ] || printf '%s\n' "$_out"
        _pane=$(printf '%s' "$_out" | tr ',' '\n' | sed -n 's/.*"pane_id" *: *"\([^"]*\)".*/\1/p' | head -n 1)
        if [ "$_rc" -ne 0 ]; then
            if [ -z "$_pane" ]; then
                am_spawn_abort
            else
                am_spawn_finish "$_pane" "$_purpose" || exit $?
            fi
            exit "$_rc"
        fi
        trap - INT TERM
        am_spawn_finish "$_pane" "$_purpose" || exit $?
        exit 0
    fi
    # §6.5e：開出來的 pane 要能說出「這是誰、為了什麼開的」。歸屬由 daemon 從行程環境推斷（AM_BOT_ID
    # 一定帶得下去），這裡只補**用途**：`--purpose <文字>` 是我們自己的旗標，轉發前剝掉。
    # 沒有 curl／沒有 token 就只是少一個字串，pane 照開。
    if [ -n "$_purpose" ] && [ -z "${AM_CHILD_TOKEN:-}" ] && [ -n "${AM_BOT_ID:-}" ] && am_principal_headers >/dev/null && [ -n "${AM_PORT:-}" ] && command -v curl >/dev/null 2>&1; then
        _out=$(am_herdr "$_sub1" "$_sub2" "$@")
        _rc=$?
        printf '%s\n' "$_out"
        [ "$_rc" -eq 0 ] || exit "$_rc"
        # 回應裡第一個 pane_id 就是剛開出來的那顆（herdr 0.8.2 schema：pane_created 只有 `pane`，tab_created／
        # workspace_created 只有 `root_pane` 帶 pane_id）。冒號兩邊有沒有空白都認。
        _pane=$(printf '%s' "$_out" | tr ',' '\n' | sed -n 's/.*"pane_id" *: *"\([^"]*\)".*/\1/p' | head -n 1)
        [ -n "$_pane" ] || exit 0
        am_curl_bot -s -m 2 -X POST "http://127.0.0.1:${AM_PORT}/relay/pane" \
            --data-urlencode "bot_id=${AM_BOT_ID}" \
            --data-urlencode "pane_id=${_pane}" \
            --data-urlencode "purpose=${_purpose}" >/dev/null 2>&1 || true
        exit 0
    fi
    am_exec "$_sub1" "$_sub2" "$@"
}

# `agent list` 之後把子 agent 的 prompt cache 還熱多久印到 stderr（使用者 2026-10-04：派工優先用 cache 還熱的 child，
# 省 token）。herdr 的 JSON 原封不動在 stdout、exit code 照舊；問不到 daemon、或自己就是子 agent（不能派工），就不印。
am_agent_list() {
    am_herdr "$@"
    _rc=$?
    if [ -z "${AM_CHILD_OF:-}" ] && [ -z "${AM_CHILD_TOKEN:-}" ] && [ -n "${AM_BOT_ID:-}" ] && [ -n "${AM_PORT:-}" ] && am_principal_headers >/dev/null \
        && command -v curl >/dev/null 2>&1; then
        _kids=$(am_curl_bot -s -f -m 2 -X POST "http://127.0.0.1:${AM_PORT}/relay/kids" \
            --data-urlencode "bot_id=${AM_BOT_ID}" 2>/dev/null) || _kids=""
        [ -z "$_kids" ] || printf '%s\n' "$_kids" >&2
    fi
    exit "$_rc"
}

AM_HERDR=$(am_real_herdr | head -n 1)
if [ -z "$AM_HERDR" ]; then
    printf 'agents-manager: 找不到真正的 herdr（把它的路徑放進 AM_REAL_HERDR）\n' >&2
    exit 127
fi

# A single wrapper is shared with child principal support added by the credential slice.
am_principal_curl() { am_curl_bot "$@"; }

_AM_HERDR_SESSION=""; _AM_HERDR_MACHINE=""; _AM_HERDR_REMOTE=""; _AM_HERDR_REMOTE_KEYS=""; _AM_HERDR_HANDOFF=""
if [ -n "${AM_BOT_ID:-}" ]; then
    while [ "$#" -gt 0 ]; do
        case "$1" in
            --session|--machine)
                _flag=$1; shift; [ "$#" -gt 0 ] || { printf 'agents-manager: %s 缺少值\n' "$_flag" >&2; exit 75; }
                [ -n "$1" ] && am_arg_ok "$1" || exit 75
                if [ "$_flag" = --session ]; then [ -z "$_AM_HERDR_SESSION" ] || exit 75; _AM_HERDR_SESSION=$1
                else [ -z "$_AM_HERDR_MACHINE" ] || exit 75; _AM_HERDR_MACHINE=$1; fi
                shift ;;
            --session=*|--machine=*)
                _flag=${1%%=*}; _value=${1#*=}; [ -n "$_value" ] && am_arg_ok "$_value" || exit 75
                if [ "$_flag" = --session ]; then [ -z "$_AM_HERDR_SESSION" ] || exit 75; _AM_HERDR_SESSION=$_value
                else [ -z "$_AM_HERDR_MACHINE" ] || exit 75; _AM_HERDR_MACHINE=$_value; fi
                shift ;;
            --remote|--remote-keybindings)
                _flag=$1; shift; [ "$#" -gt 0 ] && am_arg_ok "$1" || exit 75
                if [ "$_flag" = --remote ]; then _AM_HERDR_REMOTE=$1; else _AM_HERDR_REMOTE_KEYS=$1; fi
                shift ;;
            --remote=*|--remote-keybindings=*)
                _flag=${1%%=*}; _value=${1#*=}; [ -n "$_value" ] && am_arg_ok "$_value" || exit 75
                if [ "$_flag" = --remote ]; then _AM_HERDR_REMOTE=$_value; else _AM_HERDR_REMOTE_KEYS=$_value; fi
                shift ;;
            --handoff) _AM_HERDR_HANDOFF=1; shift ;;
            -h|--help|-V|--version|--skill|--default-config) break ;;
            -*) printf 'agents-manager: 無法驗證此 herdr 全域旗標：%s\n' "$1" >&2; exit 75 ;;
            *) break ;;
        esac
    done
fi
am_herdr() {
    [ -z "$_AM_HERDR_HANDOFF" ] || set -- --handoff "$@"
    [ -z "$_AM_HERDR_REMOTE_KEYS" ] || set -- --remote-keybindings "$_AM_HERDR_REMOTE_KEYS" "$@"
    [ -z "$_AM_HERDR_REMOTE" ] || set -- --remote "$_AM_HERDR_REMOTE" "$@"
    [ -z "$_AM_HERDR_SESSION" ] || set -- --session "$_AM_HERDR_SESSION" "$@"
    [ -z "$_AM_HERDR_MACHINE" ] || set -- --machine "$_AM_HERDR_MACHINE" "$@"
    "$AM_HERDR" "$@"
}
am_exec() {
    [ -z "$_AM_HERDR_HANDOFF" ] || set -- --handoff "$@"
    [ -z "$_AM_HERDR_REMOTE_KEYS" ] || set -- --remote-keybindings "$_AM_HERDR_REMOTE_KEYS" "$@"
    [ -z "$_AM_HERDR_REMOTE" ] || set -- --remote "$_AM_HERDR_REMOTE" "$@"
    [ -z "$_AM_HERDR_SESSION" ] || set -- --session "$_AM_HERDR_SESSION" "$@"
    [ -z "$_AM_HERDR_MACHINE" ] || set -- --machine "$_AM_HERDR_MACHINE" "$@"
    exec "$AM_HERDR" "$@"
}
am_authorize_pane() {
    _auth_kind=$1; _auth_target=$2
    _auth_base=$(am_daemon_base) || { printf 'agents-manager: 此 bot 啟動時沒拿到 daemon 位址（可能 SSH_CONNECTION 缺失或無效）；請檢查 SSH 或設定 daemon_url 覆寫，再在 AG Man 重啟它\n' >&2; return 77; }
    am_principal_headers >/dev/null && command -v curl >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1 || { printf 'agents-manager: 無法確認 daemon 授權\n' >&2; return 77; }
    _auth_body=$(python3 -c 'import json,sys; print(json.dumps(dict(kind=sys.argv[1],target=sys.argv[2] or None,session=sys.argv[3] or None,machine=sys.argv[4] or None)))' "$_auth_kind" "$_auth_target" "$_AM_HERDR_SESSION" "$_AM_HERDR_MACHINE") || return 75
    _auth_out=$(am_principal_curl --noproxy '*' --connect-timeout 2 --max-time 5 -sS -w '\n%{http_code}' -H 'Content-Type: application/json' --data-binary "$_auth_body" "${_auth_base%/}/api/pane-authorize") || { printf 'agents-manager: daemon 無法確認 pane 授權\n' >&2; return 75; }
    _auth_code=$(printf '%s\n' "$_auth_out" | tail -n 1); _auth_reply=$(printf '%s\n' "$_auth_out" | sed '$d')
    case "$_auth_code" in 2??) : ;; 401|403) printf 'agents-manager: daemon 拒絕 pane 操作；請改用 agent prompt：%s\n' "$_auth_reply" >&2; return 77 ;; *) printf 'agents-manager: daemon 無法確認 pane 授權（HTTP %s）\n' "$_auth_code" >&2; return 75 ;; esac
    _AM_AUTH_PANE=$(printf '%s' "$_auth_reply" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("allowed") is True; p=d.get("pane_id", ""); assert isinstance(p,str); print(p)' 2>/dev/null) || { printf 'agents-manager: daemon 授權回應無法解析\n' >&2; return 75; }
    [ "$_auth_kind" = context ] || [ -n "$_AM_AUTH_PANE" ] || return 75
}
# Managed calls may not enter an interactive client or mutate shared server state.
if [ -n "${AM_BOT_ID:-}" ]; then
    case "${1:-} ${2:-}" in
        'agent '*|'pane '*|'terminal session'|'tab '*|'workspace '*|'worktree '*|'notification '*|'status '*|'api snapshot'|'api schema'|'session list'|'integration install'|'models '*|'--help '*|'-h '*|'--version '*|'-V '*|'--skill '*|'--default-config '*) : ;;
        *) printf 'agents-manager: 受管 bot 不允許此 herdr 命令\n' >&2; exit 75 ;;
    esac
    if [ -n "$_AM_HERDR_REMOTE" ] || [ -n "$_AM_HERDR_HANDOFF" ]; then
        printf 'agents-manager: 受管 bot 不允許互動式遠端連線或 handoff\n' >&2; exit 75
    fi
fi
if [ -n "${AM_BOT_ID:-}" ] && { [ -n "$_AM_HERDR_REMOTE" ] || [ -n "$_AM_HERDR_REMOTE_KEYS" ] || [ -n "$_AM_HERDR_HANDOFF" ]; }; then
    case "${1:-} ${2:-}" in
        'agent prompt'|'agent start'|'agent send-keys'|'agent attach'|'agent rename'|'pane send-text'|'pane send-keys'|'pane run'|'pane close'|'pane rename'|'pane input'|'pane report-agent'|'pane report-agent-session'|'pane release-agent'|'pane report-metadata'|'tab close'|'workspace close')
            printf 'agents-manager: 無法驗證遠端 attach／handoff 的寫入目標\n' >&2; exit 75 ;;
    esac
fi
if [ -n "${AM_BOT_ID:-}" ] && { [ -n "$_AM_HERDR_SESSION" ] || [ -n "$_AM_HERDR_MACHINE" ]; }; then
    case "${1:-} ${2:-}" in
        'agent prompt'|'agent start') am_authorize_pane context '' || exit $? ;;
    esac
fi

am_authorize_report() {
    _report_target=""; _report_skip=0; _report_current=0
    for _arg in "$@"; do
        if [ "$_report_skip" = pane ]; then [ -z "$_report_target" ] || return 75; _report_target=$_arg; _report_skip=0; continue; fi
        if [ "$_report_skip" = value ]; then _report_skip=0; continue; fi
        case "$_arg" in
            --) break ;;
            --pane) _report_skip=pane ;;
            --pane=*) [ -z "$_report_target" ] || return 75; _report_target=${_arg#--pane=} ;;
            --current) printf 'agents-manager: 請明確指定 pane ID，以確認寫入目標\n' >&2; return 75 ;;
            --source|--agent|--state|--message|--seq|--agent-session-id|--agent-session-path|--session-start-source|--applies-to-source|--title|--display-agent|--state-label|--token|--clear-token|--ttl-ms|--right-click) _report_skip=value ;;
            --*=*|--clear-title|--clear-display-agent|--clear-state-labels) : ;;
            -*) printf 'agents-manager: 無法驗證 pane 選項 %s\n' "$_arg" >&2; return 75 ;;
            *) [ -z "$_report_target" ] || return 75; _report_target=$_arg ;;
        esac
    done
    [ "$_report_skip" = 0 ] || return 75
    if [ "$_report_current" = 1 ]; then [ -z "$_report_target" ] || return 75; _report_target=${HERDR_PANE_ID:-}; fi
    [ -n "$_report_target" ] || { printf 'agents-manager: pane 目標不明\n' >&2; return 75; }
    am_authorize_pane pane "$_report_target"
}

if [ "${1:-}" = models ]; then
    am_models "$@"
    exit $?
fi

case "${1:-} ${2:-}" in
    "agent start")
        if [ -n "${AM_BOT_ID:-}" ]; then
            _start_pane=""; _want_pane=0; _help=0
            for _arg in "$@"; do
                [ "$_arg" != -- ] || break
                if [ "$_want_pane" = 1 ]; then _start_pane=$_arg; _want_pane=0; continue; fi
                case "$_arg" in --pane) _want_pane=1 ;; --pane=*) _start_pane=${_arg#--pane=} ;; -h|--help) _help=1 ;; esac
            done
            if [ "$_help" = 0 ] && [ -n "$_start_pane" ]; then am_authorize_pane pane "$_start_pane" || exit $?; fi
        fi
        am_agent_start "$@" ;;
    "agent rename")
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${3:-}" in ''|-*) printf 'agents-manager: agent 目標不明，拒絕操作\n' >&2; exit 75 ;; esac
            am_authorize_pane agent "$3" || exit $?
            shift 3; am_exec agent rename "$_AM_AUTH_PANE" "$@"
        fi
        am_agent_rename "$@" ;;
    "agent prompt") am_agent_prompt "$@" ;;
    "agent list") am_agent_list "$@" ;;
    "pane send-text" | "pane send-keys" | "pane run" | "pane close")
        case "$2" in run | send-text) if [ "$#" -gt 3 ]; then _chrome_sub=$2; _chrome_target=$3; shift 3; am_refuse_chrome_text "$_chrome_target" "$@"; set -- pane "$_chrome_sub" "$_chrome_target" "$@"; fi ;; esac
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${3:-}" in ''|-*) printf 'agents-manager: pane 目標不明，拒絕操作\n' >&2; exit 75 ;; esac
            am_authorize_pane pane "$3" || exit $?
            _sub=$2; shift 3; am_exec pane "$_sub" "$_AM_AUTH_PANE" "$@"
        fi
        am_exec "$@" ;;
    # `terminal session observe <pane>` 只讀畫面串流（同 `pane read`，不需授權）；`control <pane>` 會送輸入，
    # 比照 `pane send-keys` 先過 daemon 的 pane 授權，遠端 attach／handoff 一律拒絕。
    "terminal session")
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${3:-}" in
                observe|''|-h|--help) : ;;
                control)
                    if [ -n "$_AM_HERDR_REMOTE" ] || [ -n "$_AM_HERDR_REMOTE_KEYS" ] || [ -n "$_AM_HERDR_HANDOFF" ]; then
                        printf 'agents-manager: 無法驗證遠端 attach／handoff 的寫入目標\n' >&2; exit 75
                    fi
                    case "${4:-}" in ''|-*) printf 'agents-manager: pane 目標不明，拒絕操作\n' >&2; exit 75 ;; esac
                    am_authorize_pane pane "$4" || exit $?
                    shift 4; am_exec terminal session control "$_AM_AUTH_PANE" "$@" ;;
                *) printf 'agents-manager: 受管 bot 不允許此 herdr 命令\n' >&2; exit 75 ;;
            esac
        fi
        am_exec "$@" ;;
    "pane rename")
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${3:-}" in ''|-*) printf 'agents-manager: pane 目標不明，拒絕操作\n' >&2; exit 75 ;; esac
            am_authorize_pane pane "$3" || exit $?
            shift 3; am_exec pane rename "$_AM_AUTH_PANE" "$@"
        fi
        am_exec "$@" ;;
    "pane input" | "pane report-agent" | "pane report-agent-session" | "pane release-agent" | "pane report-metadata")
        if [ -n "${AM_BOT_ID:-}" ]; then
            _sub1=$1; _sub2=$2; shift 2
            am_authorize_report "$@" || exit $?
            am_exec "$_sub1" "$_sub2" "$@"
        fi
        am_exec "$@" ;;
    "agent send-keys" | "agent attach")
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${3:-}" in ''|-*) printf 'agents-manager: agent 目標不明，拒絕操作\n' >&2; exit 75 ;; esac
            am_authorize_pane agent "$3" || exit $?
            _sub=$2; shift 3; am_exec agent "$_sub" "$_AM_AUTH_PANE" "$@"
        fi
        am_exec "$@" ;;
    # `workspace create` 也會開一個 root pane（herdr 0.8.2 有 `--env`）。`worktree create/open` 同樣開 workspace，
    # 但沒有 `--env` 可帶：那個 pane 由 herdr server 開，什麼 AM_* 都拿不到，hook 不會觸發，也就不會送錯實例。
    "pane split" | "pane new" | "tab create" | "workspace create") am_forward_with_env "$@" ;;
    "tab close" | "workspace close")
        if [ -n "${AM_BOT_ID:-}" ]; then printf 'agents-manager: 請逐個關閉已授權的 pane\n' >&2; exit 77; fi
        am_exec "$@" ;;
    *)
        if [ -n "${AM_BOT_ID:-}" ]; then
            case "${1:-} ${2:-}" in
                "agent "|"agent list"|"agent get"|"agent read"|"agent focus"|"agent wait"|"agent explain"|"agent --help"|"agent -h"|"pane "|"pane list"|"pane current"|"pane get"|"pane layout"|"pane process-info"|"pane neighbor"|"pane edges"|"pane focus"|"pane resize"|"pane zoom"|"pane read"|"pane wait-output"|"pane --help"|"pane -h") : ;;
                agent\ *|pane\ *) printf 'agents-manager: 不支援或無法驗證的 agent／pane 操作\n' >&2; exit 75 ;;
            esac
        fi
        am_exec "$@" ;;
esac
