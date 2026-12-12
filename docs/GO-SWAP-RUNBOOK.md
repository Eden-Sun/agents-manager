# Rust → Go cutover

Use an operator Bash shell on production with the service user's home. Set `BUILDER` to the SSH alias for 3060, `SHA` to the approved full stage1 revision, `OWNER` to the restart owner and `APPROVAL` to the approval ID. Use one shell throughout. Stop on any error. Keep com.agm.daemon-update.timer disabled until the user explicitly enables it. The Go updater requires a configured go-remote builder and Bun on the sending host. Release triage can stay enabled.

## 1. Pin a separate checkout and verify Rust

Leave the shared main tree and its untracked files untouched. Only the detached checkout needs to be clean. The shared tree remains `AGM_REPO` and owns the running binaries.

```bash
set -euo pipefail
umask 077
: "${BUILDER:?}" "${SHA:?}" "${OWNER:?}" "${APPROVAL:?}"
R="$HOME/project/agents-manager"
D="$HOME/.config/agents-manager"
A="$D/supervisor/AGM"
B="$A/bin"
DB="$D/agents-manager.sqlite3"
cd "$R"
systemctl --user disable --now com.agm.daemon-update.timer
test "$(systemctl --user show -p ActiveState --value com.agm.daemon-update.service)" = inactive
test -z "${AM_DAEMON_ENGINE:-}"
test ! -e "$D/daemon.engine" && test ! -L "$D/daemon.engine" || exit 1
test -f "$DB"
test "$(sqlite3 -readonly "$DB" 'PRAGMA user_version')" = 124
df -h "$R" "$D"
git fetch origin go/stage1
test "$(git rev-parse origin/go/stage1)" = "$SHA"
mkdir -p "$HOME/.cache/agents-manager"
S=$(mktemp -d "$HOME/.cache/agents-manager/cutover.XXXXXXXX")
chmod 0700 "$S"
C="$S/checkout"
git worktree add --detach "$C" "$SHA"
test "$(git -C "$C" rev-parse HEAD)" = "$SHA"
test -z "$(git -C "$C" status --porcelain)"
O="$C/scripts/ops"
rust="$R/target/release/agents-managerd"
old=$("$rust" --version | awk '{print $3}')
git -C "$C" merge-base --is-ancestor "$old" "$SHA"
hash=$(sha256sum "$rust" | cut -c1-16)
bash "$O/daemon-engine.sh" status --repo "$R" --data-dir "$D" --port 7788 | grep -Ex 'configured=rust pids=[0-9]+ health=ok'
```

## 2. Build on 3060 and verify the transfer

Use the production Linux Bun executable on the matching architecture. Keep the Git metadata so the clean build embeds the approved SHA. The build script builds and embeds `web/dist`. With `--build-web`, it uses Node from `PATH` when available. Otherwise it creates a temporary `node` symlink to Bun (`BUN_BIN` or `bun` on `PATH`) for the web build and removes it on exit. No system-wide Node installation is required.

```bash
W=$(ssh "$BUILDER" 'mktemp -d "$HOME/agm-build.XXXXXXXX"')
git -C "$C" bundle create "$S/source.bundle" HEAD
scp "$S/source.bundle" "$BUILDER:$W/source.bundle"
scp "$(command -v bun)" "$BUILDER:$W/bun"
ssh "$BUILDER" bash -s -- "$W" "$SHA" <<'BUILD'
set -euo pipefail
export PATH="$1:$HOME/.local/go/bin:$PATH"
git init -q "$1/src"
git -C "$1/src" fetch "$1/source.bundle" HEAD
git -C "$1/src" checkout --detach "$2"
test "$(git -C "$1/src" rev-parse HEAD)" = "$2"
bash "$1/src/scripts/ops/go-daemon-build.sh" --repo "$1/src" --build-web --require-clean --out "$1/candidate"
cd "$1"
./candidate --version > candidate.version
sha256sum candidate > candidate.sha256
BUILD
scp "$BUILDER:$W/candidate" "$BUILDER:$W/candidate.sha256" "$BUILDER:$W/candidate.version" "$S/"
(cd "$S" && sha256sum -c candidate.sha256)
chmod 0700 "$S/candidate"
"$S/candidate" --version > "$S/received.version"
cmp "$S/candidate.version" "$S/received.version"
test "$(awk '{print $3}' "$S/received.version")" = "$SHA"
bash "$O/go-daemon-install.sh" --repo "$C" --bin "$S/candidate"
cmp "$S/candidate" "$C/target/release/agents-managerd-go"
```

## 3. Install helpers and snapshot online

Inspect the plan for drift before proceeding. Preserve the running Rust binary and the snapshot outside automatic backup rotation.

```bash
bash "$O/ops-install.sh" --repo "$C" --ref "$SHA" --dir "$A" --platform linux --dry-run
bash "$O/ops-install.sh" --repo "$C" --ref "$SHA" --dir "$A" --platform linux
for f in daemon-{boot,guard,engine,health,swap,update-kick}.sh daemon-start.py kick-common.sh disk-gc.sh release-triage-kick.sh; do cmp "$O/$f" "$B/$f"; done
cp -p "$rust" "$S/rust"
sqlite3 -readonly "$DB" ".backup '$S/pre-swap.sqlite3'"
chmod 0600 "$S/pre-swap.sqlite3"
test "$(stat -c %a "$S")" = 700
test "$(stat -c %a "$S/pre-swap.sqlite3")" = 600
test "$(sqlite3 -readonly "$S/pre-swap.sqlite3" 'PRAGMA user_version; PRAGMA quick_check;')" = $'124\nok'
inode=$(stat -c %i "$D/daemon.log")
offset=$(stat -c %s "$D/daemon.log")
```

## 4. Swap and check

Allow up to 60 seconds after SIGTERM before either script escalates to SIGKILL. This covers 20 seconds for HTTP requests and 30 seconds for background work. Let the script finish. The rollback command’s `--wait 60` separately allows Rust to become ready.

On 3060, polling `/api/session` every 20 ms measured these gaps from the last HTTP 200 on the outgoing daemon to the first on its replacement.

| Operation | Gap |
| --- | ---: |
| Rust → Go | 1.538 s |
| Go → Rust after an injected health failure | 1.580 s |
| Manual Go → Rust | 1.443 s |

The failed swap took 5.171 s from the last Rust response to the first restored Rust response. Go served requests in between. The isolated drill used real binaries, skipped the paid probe and disabled settling. Production timing may differ.

```bash
AGM_REPO="$R" AM_DATA="$D" AM_PORT_SWAP=7788 bash "$B/daemon-swap.sh" --engine go --sha "$SHA" --old "$old" --old-hash "$hash" --owner "$OWNER" --approval "$APPROVAL" --checkout "$C"
cmp "$S/candidate" "$R/target/release/agents-managerd-go"
bash "$B/daemon-health.sh" --engine go --port 7788 --data-dir "$D"
test "$(stat -c %i "$D/daemon.log")" = "$inode" || offset=0
tail -c "+$((offset+1))" "$D/daemon.log" > "$S/go.log"
bash "$O/go-front/post-swap-check.sh" --port 7788 --data-dir "$D" --log "$S/go.log"
```

## 5. Manual rollback only if needed

Check status first. Run the rollback block only if Go still owns the instance. Do not restore the snapshot over newer writes.

```bash
R="$HOME/project/agents-manager"
D="$HOME/.config/agents-manager"
B="$D/supervisor/AGM/bin"
bash "$B/daemon-engine.sh" status --repo "$R" --data-dir "$D" --port 7788
```

```bash
bash "$B/daemon-engine.sh" rollback-rust --repo "$R" --data-dir "$D" --port 7788 --log "$D/daemon.log" --wait 60
bash "$B/daemon-health.sh" --engine rust --port 7788 --data-dir "$D"
```

## Go to Go update

Replace every angle-bracket placeholder before running anything. None of them is a production value; the commit ids are whatever has been approved at the time.

- `<approved-target-sha>`: full 40-character commit to install.
- `<running-old-sha>`: full commit the running Go build was made from.
- `<candidate-path>`: the candidate binary on this host, already verified in section 2 (`--version` must show `<approved-target-sha>`).
- `<checkout-at-target>`: a clean checkout at `<approved-target-sha>`.
- `<owner>` and `<approval-id>`: as for the Rust cutover.

Keep `com.agm.daemon-update.timer` disabled. The restart window, lease and self-test checks in `daemon-swap.sh` apply unchanged.

```bash
set -euo pipefail
umask 077
export SHA='<approved-target-sha>' OLD='<running-old-sha>' CAND='<candidate-path>' C='<checkout-at-target>'
export OWNER='<owner>' APPROVAL='<approval-id>'
R="$HOME/project/agents-manager"
D="$HOME/.config/agents-manager"
B="$D/supervisor/AGM/bin"
test "$(cat "$D/daemon.engine")" = go
test "$(git -C "$C" rev-parse HEAD)" = "$SHA"
test "$("$CAND" --version | awk '{print $3}')" = "$SHA"
OLD_HASH=$(shasum -a 256 "$R/target/release/agents-managerd-go" | cut -c1-16)
printf '%s %s\n' "$OLD" "$OLD_HASH" > "$D/go-swap-previous.txt"
AGM_REPO="$R" AM_DATA="$D" AM_PORT_SWAP=7788 AM_GO_BIN="$R/target/release/agents-managerd-go" \
  AM_GO_LIVE_ARGS="--live --port 7788 --data-dir $D" SWAP_NEWBIN="$CAND" \
  bash "$B/daemon-swap.sh" --engine go --sha "$SHA" --old "$OLD" --old-hash "$OLD_HASH" \
  --owner "$OWNER" --approval "$APPROVAL" --checkout "$C"
cmp "$CAND" "$R/target/release/agents-managerd-go"
bash "$B/daemon-health.sh" --engine go --port 7788 --data-dir "$D" --require-sha "$SHA"
```

`daemon-swap.sh` moves the replaced build to `target/release/agents-managerd-go.prev-<OLD>-<time>-<random>` and writes `…agents-managerd-go.bak-<OLD>` before it overwrites the binary. A failed health check restores the old build automatically, and the selector stays `go`.

### Manual way back to the previous Go build

Only while Go still owns the instance. `daemon-swap.sh` refuses a downgrade by design, so use `rollback-go`. It does all of its checks before it stops anything:

1. The `--prev` file must match `--old-hash`, and its `--version` must show the commit of `--old-checkout`.
2. The old build's schema (`pinned_gen.go` in `--old-checkout`) must be at least the database's `user_version` (read-only). A newer database is refused.
3. Lease gate. If the daemon answers its health check, `agm lease safety` must report safe (no bot working or delivering), and no other swap or deploy may hold the restart lease. If the daemon does not answer, this gate is skipped and the command says so. A swap or deploy lock file (`daemon-update.lock` with a live owner, or a `daemon-swap.lease-token.*` file) is refused in every case. `--force` only skips the bots-busy part of the gate. It never skips the lock files, a held lease, unreadable state, hash, version, schema or pid checks.
4. The old binary is copied to `…agents-managerd-go.restore.<pid>` and its hash is checked.

Only then does it stop the daemon. The current build is renamed to `…agents-managerd-go.undone-*` and the copy is renamed into place. If either rename or the selector write fails, the current build is put back and restarted; if that restart also fails, the message gives the binary path and the start command. If the old build fails its health check, it is left running and the command that goes forward again is printed.

Use a clean checkout of the old commit for `<checkout-at-running-old>` (for example `git worktree add --detach <dir> "$OLD"`). Scripts come from the installed bin of the branch that contains `rollback-go`.

```bash
set -euo pipefail
export OLD_CHECKOUT='<checkout-at-running-old>'
R="$HOME/project/agents-manager"
D="$HOME/.config/agents-manager"
B="$D/supervisor/AGM/bin"
read -r OLD OLD_HASH < "$D/go-swap-previous.txt"
PREV=$(ls "$R/target/release/agents-managerd-go".prev-"$OLD"-* | head -1)
bash "$B/daemon-engine.sh" status --repo "$R" --data-dir "$D" --port 7788
AM_GO_LIVE_ARGS="--live --port 7788 --data-dir $D" bash "$B/daemon-engine.sh" rollback-go \
  --repo "$R" --data-dir "$D" --port 7788 --log "$D/daemon.log" --wait 60 \
  --prev "$PREV" --old-hash "$OLD_HASH" --old-checkout "$OLD_CHECKOUT"
bash "$B/daemon-health.sh" --engine go --port 7788 --data-dir "$D" --require-sha "$OLD"
```
