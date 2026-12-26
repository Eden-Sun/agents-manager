# Go daemon swap and rollback 操作手冊

Go 是唯一的正式 daemon。Rust daemon、Rust→Go cutover 與 rollback-rust 已移除；這份手冊只剩 Go→Go 換版與人工 rollback-go。

## Go to Go update

Replace every angle-bracket placeholder before running anything. None of them is a production value; the commit ids are whatever has been approved at the time.

- `<approved-target-sha>`: full 40-character commit to install.
- `<running-old-sha>`: full commit the running Go build was made from.
- `<candidate-path>`: the candidate binary on this host, already verified in section 2 (`--version` must show `<approved-target-sha>`).
- `<checkout-at-target>`: a clean checkout at `<approved-target-sha>`.
- `<owner>` and `<approval-id>`: the same values the approval flow issued for this swap.

`com.agm.daemon-update.timer` is enabled and runs every five minutes; the restart window goes to one owner at a time, so it does not overlap with this swap. The restart window, lease and self-test checks in `daemon-swap.sh` apply unchanged.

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

`daemon-swap.sh` moves the replaced build to `target/release/agents-managerd-go.prev-<OLD>-<time>-<random>` and writes `…agents-managerd-go.bak-<OLD>` before it overwrites the binary. A failed health check restores the old build automatically, and the selector stays `go`. When the database schema is older than the candidate build recognizes, the swap backs up the DB after the old daemon is confirmed stopped (and restarts the old daemon and aborts if that backup fails), verifies the backup, then lets the new daemon migrate it on start and requires `user_version` to reach the candidate's version; on failure it sets the migrated DB aside with its WAL/SHM (`<db>.failed-<sha>-<time>`, mode 600, path logged and recorded in last-attempt; if the set-aside fails it stops as rollback_failed and leaves everything in place), restores the backup and the old binary (the old binary is never started on the newer schema, and the restore happens only once the new daemon is confirmed stopped). Rows written after the backup was taken and before the rollback completes are not in the restored DB; they are preserved in the set-aside file for manual recovery. Set-aside files are pruned by the next successful swap, same rule as the swap backups, and disk-gc never touches them.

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
