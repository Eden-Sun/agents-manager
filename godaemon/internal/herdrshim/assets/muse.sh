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

AM_MUSE=$(am_real_muse)
if [ -z "$AM_MUSE" ]; then
    printf 'agents-manager: PATH 上找不到真正的 muse\n' >&2
    exit 127
fi

_prev=
_left=$#
while [ "$_left" -gt 0 ]; do
    _arg=$1
    shift
    case "$_prev:$_arg" in
        -c:hooks=@/*)
            _file=${_arg#hooks=@}
            if _json=$(cat "$_file" 2>/dev/null) && [ -n "$_json" ]; then
                _arg="hooks=$_json"
            else
                printf 'agents-manager: 讀不到 muse 的 hook 設定 %s，這次啟動不帶 hook\n' "$_file" >&2
                _arg='hooks={}'
            fi
            ;;
    esac
    set -- "$@" "$_arg"
    _prev=$_arg
    _left=$((_left - 1))
done

exec "$AM_MUSE" "$@"
