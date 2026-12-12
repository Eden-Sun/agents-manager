#!/bin/bash
set -eu
here=$(cd "$(dirname "$0")" && pwd)
. "$here/ops-test-guard.sh"
ops_test_guard
tmp=$(mktemp -d)
trap 'rm -rf "${tmp:?}"' EXIT
export HOME="$tmp/home"
export AM_DATA_DIR="$HOME/.config/agents-manager" AM_PORT_CHECK=45679
dir="$AM_DATA_DIR/supervisor/AGM"
bin="$dir/bin"
repo="$tmp/src"
mkdir -p "$repo/scripts" "$bin" "$repo/target/release"
cp -R "$here" "$repo/scripts/ops"
git -C "$repo" init -q
git -C "$repo" add scripts/ops
git -C "$repo" -c user.name=test -c user.email=test@example.invalid commit -qm fixture
bash "$here/ops-install.sh" --repo "$repo" --dir "$dir" --ref HEAD --platform linux > "$tmp/install"
for f in daemon-{guard,health,engine,boot,swap}.sh daemon-start.py; do
  cmp "$here/$f" "$bin/$f"
  case "$f" in *.sh) test -x "$bin/$f" ;; esac
done
printf 'go\n' > "$AM_DATA_DIR/daemon.engine"
touch "$repo/target/release/agents-managerd-go"
chmod 755 "$repo/target/release/agents-managerd-go"
printf '#!/bin/bash\ntest -e "%s/up" && echo 200\n' "$tmp" > "$tmp/curl"
printf '#!/bin/bash\necho "$*" > "%s/start"\ntouch "%s/up"\n' "$tmp" "$tmp" > "$tmp/run"
chmod 755 "$tmp/curl" "$tmp/run"
AGM_REPO="$repo" SYSTEMD_RUN_BIN="$tmp/run" CURL_BIN="$tmp/curl" DAEMON_BOOT_WAIT_SECS=2 bash "$bin/daemon-boot.sh"
grep -Fq "$bin/daemon-start.py --engine go --data-dir $AM_DATA_DIR" "$tmp/start"
echo "installed Go boot passed"

AM_DATA="$AM_DATA_DIR"
PORT="$AM_PORT_CHECK"
AGM_REPO="$repo"
DG_EXPLICIT_DATA=1
DG_EXPLICIT_PORT=1
KILL_BIN=kill
dg_verify() { return 0; }
verify_pid() { return 0; }
sleep() { seconds=$((seconds + $1)); }
kill() {
  case "$1" in
    -TERM) seconds=0 ;;
    -0) [ "$forced" = no ] && [ "$seconds" -lt "$drain" ] ;;
    -KILL) forced=$seconds ;;
  esac
}
for pair in swap:stop_daemon engine:stop_pid; do
  fn=${pair#*:}
  . <(sed -n "/^$fn() {/,/^}/p" "$bin/daemon-${pair%:*}.sh")
  forced=no
  drain=51
  "$fn" fixture
  test "$forced" = no
  drain=90
  "$fn" fixture
  test "$forced" = 60
  echo "$fn drain passed"
done

. <(sed -n '/^prune_old_binary_backups() {/,/^}/p' "$bin/daemon-swap.sh")
cd "$repo"
BAK="$repo/target/release/agents-managerd.bak-old"
PREV="$repo/target/release/agents-managerd-go.prev-old"
touch "$BAK" "$PREV"
prune_old_binary_backups
test -f "$BAK" && test -f "$PREV" || exit 1
echo "rollback files passed"
