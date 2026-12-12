use std::path::{Path, PathBuf};

pub const NAME: &str = "muse";

pub const HOOKS_FILE: &str = "muse-hooks.json";

pub const RUN_ENV_DIR: &str = "muse-hook-env";

pub fn run_env_path(bot_dir: &str, run_id: &str) -> anyhow::Result<String> {
    if run_id.is_empty() || !run_id.chars().all(|c| c.is_ascii_alphanumeric() || "-_".contains(c)) {
        anyhow::bail!("muse hooks need the run id from the pane environment");
    }
    Ok(format!("{bot_dir}/{RUN_ENV_DIR}/{run_id}"))
}

pub const SHIM_SH: &str = r##"#!/bin/sh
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

am_run_env() {
    case "${AM_RUN_ID:-}" in '' | *[!A-Za-z0-9_-]*) return 1 ;; esac
    _dir=$1/muse-hook-env
    _tmp=$_dir/$AM_RUN_ID.tmp
    (
        umask 077
        mkdir -p "$_dir" && chmod 700 "$_dir" && rm -f "$_tmp" || exit 1
        for _k in AM_HOOK_TOKEN AM_BOT_ID AM_RUN_ID AM_PORT AM_DAEMON_URL AM_DATA_DIR AM_INSTANCE AM_REAL_HERDR HERDR_PANE_ID HERDR_SESSION HERDR_SOCKET_PATH XDG_DATA_HOME; do
            eval "_v=\${$_k:-}"
            case "$_v" in '' | *"
"*) continue ;; esac
            printf '%s=%s\n' "$_k" "$_v" || exit 1
        done > "$_tmp" && mv -f "$_tmp" "$_dir/$AM_RUN_ID"
    ) 2>/dev/null || return 1
    ls -1t "$_dir" 2>/dev/null | tail -n +4 | while IFS= read -r _f; do
        case "$_f" in "$AM_RUN_ID" | *[!A-Za-z0-9._-]*) continue ;; esac
        rm -f "$_dir/$_f"
    done
    return 0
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
            if [ -n "${AM_CHILD_OF:-}" ]; then
                _arg='hooks={}'
            elif _json=$(cat "$_file" 2>/dev/null) && [ -n "$_json" ]; then
                _arg="hooks=$_json"
                am_run_env "${_file%/*}" || printf 'agents-manager: 寫不進 muse 的 hook 環境檔，這次的 hook 事件改走 spool\n' >&2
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
"##;

pub fn install_local(bot_dir: &Path) -> std::io::Result<PathBuf> {
    let dir = crate::shim_refresh::bin_dir(bot_dir);
    crate::shim_refresh::write_atomic(&dir.join(NAME), SHIM_SH)?;
    Ok(dir)
}

pub async fn install_remote(conn: &crate::hosts::HostConn, remote_bot_dir: &str) -> anyhow::Result<String> {
    let r = crate::shim_refresh::sync_remote(conn, &[remote_bot_dir.to_string()], &[NAME], true).await?;
    if !r.failed.is_empty() {
        anyhow::bail!("remote muse shim install failed: {:?}", r.failed);
    }
    Ok(format!("{remote_bot_dir}/bin"))
}

#[cfg(all(test, unix))]
#[path = "muse_shim_tests.rs"]
mod tests;
