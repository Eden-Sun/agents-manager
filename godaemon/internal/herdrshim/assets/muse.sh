#!/bin/sh
set +x

am_real_muse() {
    _self=$(CDPATH= cd "$(dirname "$0")" 2>/dev/null && pwd -P)
    printf '%s\n' "$PATH" | tr ':' '\n' | {
        while IFS= read -r _d; do
            [ -n "$_d" ] || _d=.
            _abs=$(CDPATH= cd "$_d" 2>/dev/null && pwd -P) || continue
            [ "$_abs" = "$_self" ] && continue
            _bot=${_abs%/bin}
            if [ "$_bot" != "$_abs" ]; then
                case "${_bot%/*}" in
                    */bots) continue ;;
                esac
            fi
            if [ -f "$_abs/muse" ] && [ -x "$_abs/muse" ]; then
                printf '%s\n' "$_abs/muse"
                break
            fi
        done
    }
}

am_run_env() (
    umask 077
    CDPATH= cd -P "$_bot_dir" && [ "$(pwd -P)" = "$_bot_dir" ] || exit 1
    [ ! -L muse-hook-env ] || exit 1
    [ -d muse-hook-env ] || mkdir -m 700 muse-hook-env || exit 1
    CDPATH= cd -P ./muse-hook-env && [ "$(pwd -P)" = "$_bot_dir/muse-hook-env" ] || exit 1
    chmod 700 . || exit 1
    [ ! -e "./$AM_RUN_ID" ] && [ ! -L "./$AM_RUN_ID" ] || exit 1
    _tmp=$(mktemp ./.muse-env.XXXXXXXX) || exit 1
    trap 'rm -f "$_tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    for _k in AM_HOOK_TOKEN AM_BOT_ID AM_RUN_ID AM_PORT AM_DAEMON_URL AM_DATA_DIR AM_INSTANCE AM_REAL_HERDR HERDR_PANE_ID HERDR_SESSION HERDR_SOCKET_PATH XDG_DATA_HOME XDG_CONFIG_HOME; do
        eval "_v=\${$_k:-}"
        case "$_v" in '' | *"
"*) continue ;; esac
        printf '%s=%s\n' "$_k" "$_v" || exit 1
    done > "$_tmp" || exit 1
    ln -n "$_tmp" "./$AM_RUN_ID"
)

am_fail() {
    printf '%s\n' 'agents-manager: could not prepare muse hooks' >&2
    exit 1
}

AM_MUSE=$(am_real_muse)
if [ -z "$AM_MUSE" ]; then
    printf 'agents-manager: PATH 上找不到真正的 muse\n' >&2
    exit 127
fi

_prev=
_hook_env=
_left=$#
while [ "$_left" -gt 0 ]; do
    _arg=$1
    shift
    case "$_prev:$_arg" in
        -c:hooks=@*|--config:hooks=@*)
            if [ -n "${AM_CHILD_OF:-}" ]; then
                _arg='hooks={}'
            else
                case "${AM_RUN_ID:-}" in '' | *[!A-Za-z0-9_-]*) am_fail ;; esac
                case "${AM_BOT_ID:-}" in '' | *[!A-Za-z0-9_-]*) am_fail ;; esac
                _bin=$(dirname "$0")
                _suffix=/bots/$AM_BOT_ID
                case "$_bin" in /*"$_suffix/bin") ;; *) am_fail ;; esac
                _root=$(CDPATH= cd -P "${_bin%"$_suffix/bin"}" && pwd -P) || am_fail
                _bot_dir=$_root$_suffix
                [ ! -L "$_root/bots" ] && [ ! -L "$_bot_dir" ] && [ ! -L "$_bot_dir/bin" ] || am_fail
                _hooks=${_arg#hooks=@}
                _hooks_suffix=$_suffix/$AM_RUN_ID-muse-hooks.json
                case "$_hooks" in /*"$_hooks_suffix") ;; *) am_fail ;; esac
                _hooks_root=$(CDPATH= cd -P "${_hooks%"$_hooks_suffix"}" && pwd -P) || am_fail
                [ "$_hooks_root" = "$_root" ] || am_fail
                _file=$_root$_hooks_suffix
                [ ! -L "$_file" ] && [ -f "$_file" ] || am_fail
                _json=$(cat "$_file") && [ -n "$_json" ] || am_fail
                _hook_env=1
                _arg="hooks=$_json"
            fi
            ;;
        *:-c=hooks=@*|*:--config=hooks=@*) am_fail ;;
    esac
    set -- "$@" "$_arg"
    _prev=$_arg
    _left=$((_left - 1))
done

[ -z "$_hook_env" ] || am_run_env || am_fail
exec "$AM_MUSE" "$@"
