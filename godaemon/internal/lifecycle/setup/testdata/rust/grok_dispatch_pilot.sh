#!/bin/sh
# agents-manager grok dispatcher (SPEC §12). Rewritten by the daemon on every grok bot start; no-op outside daemon panes.
[ -n "$AM_BOT_ID" ] && [ -n "$AM_HOOK_TOKEN" ] || exit 0
[ "${AM_INSTANCE:-}" = 'pilot' ] || exit 0
exec '/opt/am/agents-managerd' hook grok --bot "$AM_BOT_ID" --port "${AM_PORT:-7788}" --data-dir '/var/lib/am'
