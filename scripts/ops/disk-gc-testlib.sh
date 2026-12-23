# shellcheck shell=bash
. "$HERE/../test-assertions.sh" || exit 1
check() {
  if grep -q -- "$2" "$3" 2>/dev/null; then echo "ok   - $1"; PASS=$((PASS + 1))
  else echo "FAIL - $1"; echo "      找不到 '$2'，實際內容："; sed 's/^/      /' "$3" 2>/dev/null | head -20; FAIL=$((FAIL + 1)); fi
}
exists() { [ -e "$2" ] && { echo "ok   - $1"; PASS=$((PASS + 1)); } || { echo "FAIL - $1（$2 不見了）"; FAIL=$((FAIL + 1)); }; }
gone() { [ ! -e "$2" ] && { echo "ok   - $1"; PASS=$((PASS + 1)); } || { echo "FAIL - $1（$2 還在）"; FAIL=$((FAIL + 1)); }; }

SLEEPERS=""
setup() {
  ROOT="$(mktemp -d)"
  export HOME="$ROOT/home"
  AGM_DIR="$HOME/.config/agents-manager/supervisor/AGM"
  FIX="$ROOT/fix"; BIN="$ROOT/fakebin"
  REPO="$HOME/project/agents-manager"
  mkdir -p "$AGM_DIR/bin" "$HOME/.cache/agents-manager" "$REPO/.claude/worktrees" "$FIX" "$BIN"
  git -C "$REPO" init -q -b main
  git -C "$REPO" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
  git -C "$REPO" update-ref refs/remotes/origin/main HEAD
  cp "$HERE/disk-gc.sh" "$AGM_DIR/bin/disk-gc.sh"
  LOG="$AGM_DIR/disk-gc.log"; : > "$LOG"
  GOC="$HOME/.cache/go-build"
  : > "$FIX/agm.log"
  cat > "$BIN/agm" <<STUB
#!/bin/bash
echo "agm \$*" >> "$FIX/agm.log"
exit 0
STUB
  cat > "$BIN/df" <<STUB
#!/bin/bash
pct=\$(cat "$FIX/pct" 2>/dev/null || echo 50)
echo "Filesystem 1024-blocks Used Available Capacity Mounted"
echo "/dev/fake 1000000000 500000000 524288000 \${pct}% /"
STUB
  chmod 755 "$BIN"/*
}
teardown() {
  for p in $SLEEPERS; do kill "$p" 2>/dev/null; done; SLEEPERS=""
  rm -rf "$ROOT"
}
if touch -d '30 days ago' "$(mktemp)" 2>/dev/null; then
  old() { touch -d '30 days ago' "$@"; }
else
  old() { touch -t "$(date -v-30d +%Y%m%d%H%M)" "$@"; }
fi
hours_old() {
  local h="$1"; shift
  touch -d "${h} hours ago" "$@" 2>/dev/null || touch -t "$(date -v-"${h}"H +%Y%m%d%H%M)" "$@"
}
mk_go_cache() {
  local c="$1"
  mkdir -p "$c/00" "$c/ab" "$c/ff"
  printf 'This directory holds cached build artifacts from the Go build system.\n' > "$c/README"
  : > "$c/trim.txt"
}
blob() { mkdir -p "${1%/*}"; head -c $(($2 * 1024)) /dev/zero > "$1"; }
run() { PATH="$BIN:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" AGM_REPO="$REPO" DF_BIN="$BIN/df" AGM_BIN="$BIN/agm" DISK_GC_GH_BIN="$BIN/gh-none" DISK_GC_LOG="$LOG" bash "$AGM_DIR/bin/disk-gc.sh" >/dev/null 2>&1; echo $?; }
