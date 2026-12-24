#!/bin/sh
# agents-manager agy dispatcher (SPEC agy). Rewritten by the daemon on every agy bot start; no-op outside daemon panes.
# agy runs this synchronously and reads stdout as a decision: hook events answer `{}`, the status line prints nothing.
# PreToolUse 放行也是空的：1.4.7 把 `{}` 判成拒絕（tool call denied by pre-tool hook），空 stdout 才是「沒有決定」。
AM_EVENT=${1:-}
am_reply() { case $AM_EVENT in state|PreToolUse) ;; *) printf '{}\n' ;; esac; }
[ -n "$AM_BOT_ID" ] && [ -n "$AM_HOOK_TOKEN" ] || { am_reply; exit 0; }
[ "${AM_INSTANCE:-}" = 'pilot' ] || { am_reply; exit 0; }
if [ "$AM_EVENT" = PreToolUse ]; then
# 廣域 kill 守門（#1884）：只有「要擋」時 hook 才印決策 JSON（以 `{` 開頭），原樣交給 agy；其餘一律 `{}`。
AM_TO=$(command -v timeout 2>/dev/null || command -v gtimeout 2>/dev/null)
am_guard() { if [ -n "$AM_TO" ]; then "$AM_TO" 3 '/opt/am/agents-managerd' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/var/lib/am' --event PreToolUse; else exec 3<&0; AM_TF=$(mktemp) || return 1; '/opt/am/agents-managerd' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/var/lib/am' --event PreToolUse <&3 >"$AM_TF" & AM_GP=$!; ( sleep 3; kill -9 "$AM_GP" ) >/dev/null 2>&1 & AM_WD=$!; wait "$AM_GP"; AM_GRC=$?; kill "$AM_WD" 2>/dev/null; cat "$AM_TF"; rm -f "$AM_TF"; return "$AM_GRC"; fi 2>/dev/null; }
AM_OUT=$(am_guard); AM_RC=$?
[ "$AM_RC" -eq 0 ] || { printf '%s\n' '{"decision":"deny","reason":"擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"}'; exit 0; }
case $AM_OUT in '{'*) printf '%s\n' "$AM_OUT"; exit 0 ;; esac
am_reply; exit 0
fi
if [ "$AM_EVENT" = SessionStart ] || [ "$AM_EVENT" = PreInvocation ]; then
AM_OUT=$('/opt/am/agents-managerd' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/var/lib/am' --event "$AM_EVENT" 2>/dev/null) || AM_OUT=
case $AM_OUT in '{'*) printf '%s\n' "$AM_OUT"; exit 0 ;; esac
am_reply; exit 0
fi
'/opt/am/agents-managerd' hook agy --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/var/lib/am' --event "$AM_EVENT" >/dev/null || true
am_reply
exit 0
