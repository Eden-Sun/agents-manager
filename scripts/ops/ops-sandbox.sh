#!/bin/bash
set -u
[ $# -ge 1 ] || { echo "用法：ops-sandbox.sh <指令…>" >&2; exit 2; }
command -v bwrap >/dev/null 2>&1 || { echo "ops-sandbox: 找不到 bwrap，無法隔離" >&2; exit 76; }
bwrap --unshare-pid --unshare-net --ro-bind / / --proc /proc true 2>/dev/null || { echo "ops-sandbox: bwrap 無法建立隔離的網路／PID namespace" >&2; exit 76; }

top=$(git rev-parse --show-toplevel) || exit 76
common=$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)") || exit 76
home=${HOME:?}
case "$top/" in "$home/.config/"*|"$home/.config/agents-manager/"*) echo "ops-sandbox: 工作樹在 ~/.config 底下，拒絕" >&2; exit 76 ;; esac

args=(--die-with-parent --unshare-pid --unshare-net --unshare-ipc --unshare-uts
  --ro-bind / / --dev /dev --proc /proc
  --tmpfs /run --tmpfs /tmp --tmpfs /var/tmp --tmpfs "$home")

hidden() {
  case "$1/" in "$home/.config/"*|"$home/.claude/"*|"$home/.ssh/"*|"$home/.codex/"*|"$home/.cache/"*) return 0 ;; esac
  return 1
}
bound=" "
ro() {
  local d=$1
  [ -e "$d" ] || return 0
  case "$d/" in "$home/"*) ;; *) return 0 ;; esac
  hidden "$d" && return 0
  case "$bound" in *" $d "*) return 0 ;; esac
  bound+="$d "
  args+=(--ro-bind "$d" "$d")
}
IFS=: read -r -a path_dirs <<<"${PATH:-}"
for d in "${path_dirs[@]}"; do ro "$d"; done
ro "$home/.local/go"
ro "$home/go"
ro "$common"
args+=(--ro-bind "$top" "$top")
box_home=/tmp/ops-home
args+=(--dir "$box_home")
[ -f "$home/.gitconfig" ] && args+=(--ro-bind "$home/.gitconfig" "$box_home/.gitconfig")
if [ -n "${AM_CANARY_DIR:-}" ] && [ -d "$AM_CANARY_DIR" ]; then
  args+=(--bind "$AM_CANARY_DIR" "$AM_CANARY_DIR")
fi

clean_path=
for d in "${path_dirs[@]}"; do
  case "$d/" in "$home/"*) hidden "$d" && continue ;; esac
  clean_path+="${clean_path:+:}$d"
done

exec bwrap "${args[@]}" --chdir "$PWD" \
  --unsetenv DBUS_SESSION_BUS_ADDRESS --unsetenv HERDR_SOCKET --unsetenv HERDR_PANE_ID \
  --unsetenv AM_BOT_TOKEN --unsetenv AM_HOOK_TOKEN --unsetenv AM_PORT \
  --unsetenv XDG_CONFIG_HOME --unsetenv XDG_CACHE_HOME --unsetenv XDG_DATA_HOME --unsetenv XDG_STATE_HOME \
  --setenv HOME "$box_home" --setenv XDG_RUNTIME_DIR /tmp/xdg-runtime --setenv TMPDIR /tmp \
  --setenv PATH "$clean_path" \
  -- "$@"
