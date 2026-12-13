#!/bin/sh
# agents-manager agy dispatcher (SPEC §12a.12, remote host). Installed by the daemon; no-op outside daemon panes.
# agy runs this synchronously and reads stdout as a decision: hook events answer JSON, the status line prints nothing.
AM_EVENT=$(printf '%s' "${1:-}" | tr -cd 'A-Za-z')
am_reply() { case $AM_EVENT in state|PreToolUse) ;; *) printf '{}\n' ;; esac; }
am_inject() {
  if command -v python3 >/dev/null 2>&1; then
    R=$(printf '%s' "$PAYLOAD" | python3 -c '__AM_REPLY_PY__' "$AM_EVENT" 2>/dev/null)
    case "$R" in '{'*) printf '%s\n' "$R"; return 0 ;; esac
  fi
  return 1
}
[ -n "$AM_BOT_ID" ] && [ -n "$AM_HOOK_TOKEN" ] || { cat >/dev/null 2>&1; am_reply; exit 0; }
__AM_GATE__PAYLOAD=$(head -c 1048576)
[ -n "$PAYLOAD" ] || PAYLOAD='{}'
H="$HOME/__AM_ROOT__/bots/$AM_BOT_ID/hook.sh"
if [ -x "$H" ]; then
  if command -v python3 >/dev/null 2>&1; then
    OUT=$(printf '%s' "$PAYLOAD" | python3 -c '__AM_PY__' "$AM_EVENT" 2>/dev/null)
    case "$OUT" in '{'*) PAYLOAD="$OUT" ;; esac
  else
    case "$PAYLOAD" in
      '{}') PAYLOAD="{\"hookEventName\":\"$AM_EVENT\"}" ;;
      '{'*) PAYLOAD="{\"hookEventName\":\"$AM_EVENT\",${PAYLOAD#\{}" ;;
    esac
  fi
  printf '%s' "$PAYLOAD" | "$H" agy "$AM_BOT_ID" - >/dev/null 2>&1 || true
fi
case "$AM_EVENT" in
  SessionStart) am_inject || printf '%s\n' __AM_FALLBACK_REPLY__ ;;
  PreInvocation) am_inject || am_reply ;;
  *) am_reply ;;
esac
exit 0
