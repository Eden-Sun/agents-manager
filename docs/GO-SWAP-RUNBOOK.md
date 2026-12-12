# Rust → Go 正式換版指令

本文件是正式主機上 Rust → Go 換版、驗證與退回的逐步指令。照順序跑；每步都寫明預期輸出，不符合就停，不要往下做。
前提：`docs/GO-CUTOVER-READS.md` 的「後面幾批的切換限制」與「轉 live 前必改的程式」已逐條確認；本文件不重複檢查那些項目。

## 事實（正式主機）

- repo：`/home/ubuntu/project/agents-manager`
- 資料目錄：`/home/ubuntu/.config/agents-manager`（DB 為 `agents-manager.sqlite3`，`PRAGMA user_version` = 124）
- AGM 安裝目錄：`/home/ubuntu/.config/agents-manager/supervisor/AGM`（`bin/` 放換版與開機腳本）
- 埠：7788
- 線上 daemon：Rust，以 `./target/release/agents-managerd serve` 啟動（cmdline 為相對路徑）
- 引擎選擇檔 `daemon.engine`：尚未存在（等同 `rust`）
- 磁碟：約 97 GB 可用

以下用到的變數（開始前設好）：

```sh
REPO=/home/ubuntu/project/agents-manager
DATA=/home/ubuntu/.config/agents-manager
AGM=/home/ubuntu/.config/agents-manager/supervisor/AGM
DB=$DATA/agents-manager.sqlite3
SHA=<要換上的完整 commit sha，40 碼>
OWNER=<換版者的 agent 名>
APPROVAL=<核准單號>
```

## 0. 前置確認

1. daemon-update 排程必須維持停用。它會自己建置 Rust、且呼叫 daemon-swap 時不帶 `--engine`，換到 Go 之後會把 Rust 換回去或中止。

   ```sh
   systemctl --user is-enabled com.agm.daemon-update.timer
   ```
   預期：`disabled`。不是就停，先停用。

2. 只能有一顆 daemon 在跑：

   ```sh
   bash $REPO/scripts/ops/daemon-engine.sh status --repo $REPO --data-dir $DATA --port 7788
   ```
   預期：`configured=rust pids=<一個 pid> health=ok`。`pids` 有兩個以上就停。

3. 記下線上 Rust 的 commit（第 3 步的 `--old`）與它的 binary 雜湊（`--old-hash`）：

   ```sh
   OLD_SHA=$($REPO/target/release/agents-managerd --version | head -n 1 | awk '{print $3}')
   OLD_HASH=$(shasum -a 256 $REPO/target/release/agents-managerd | cut -c1-16)
   echo "$OLD_SHA $OLD_HASH"
   git -C $REPO cat-file -e "${OLD_SHA}^{commit}" && echo old-commit-ok
   ```
   預期：兩個值都有、最後一行 `old-commit-ok`。缺少就停（守門用它判斷是否降版）。

## 1. 建置（在建置主機，不在正式主機）

建置主機上有一份完整的 `.git` checkout，HEAD 已切到 `$SHA`，且 `web/` 可以用 bun 建置。以下指令在建置主機執行，`<BUILD_CHECKOUT>` 是那份 checkout 的絕對路徑：

```sh
cd <BUILD_CHECKOUT>
git rev-parse HEAD
git status --porcelain
```
預期：HEAD 等於 `$SHA`；`git status` 沒有輸出。

```sh
bash scripts/ops/go-daemon-build.sh --repo <BUILD_CHECKOUT> --out <BUILD_CHECKOUT>/target/release/agents-managerd-go --build-web --require-clean
echo "build_rc=$?"
<BUILD_CHECKOUT>/target/release/agents-managerd-go --version | head -n 1
sha256sum <BUILD_CHECKOUT>/target/release/agents-managerd-go
```
預期：`build_rc=0`；版本行為 `agents-managerd-go go1.27.4 $SHA`（完整 40 碼、沒有 `-dirty`）；記下 sha256 值 `NEW_HASH`。

不要加 `-buildvcs=false`，不要在沒有 `.git` 的目錄建置：沒有 `.git` 時 `--version` 內嵌的 sha 會錯，換版守門會拒絕。

## 2. 搬到正式主機並核對雜湊

```sh
scp <BUILD_HOST>:<BUILD_CHECKOUT>/target/release/agents-managerd-go $REPO/target/release/agents-managerd-go
sha256sum $REPO/target/release/agents-managerd-go
```
預期：sha256 等於第 1 步的 `NEW_HASH`。不等就刪掉這份（`rm -f $REPO/target/release/agents-managerd-go`）、停下。

```sh
$REPO/target/release/agents-managerd-go --version | head -n 1
```
預期：同第 1 步的版本行。

`<BUILD_HOST>` 與 `<BUILD_CHECKOUT>` 由操作者填入，不寫在本文件裡。

## 3. 安裝換版與開機腳本（ops-install）

正式主機的 repo 必須已有 `$SHA`（已併入 main 或在 HEAD 可見）：

```sh
git -C $REPO cat-file -e "${SHA}^{commit}" && echo sha-present
bash $REPO/scripts/ops/ops-install.sh --repo $REPO --ref $SHA --dir $AGM --platform linux --dry-run
```
預期：`sha-present`；列出 `would-install bin/daemon-guard.sh`、`bin/daemon-engine.sh`、`bin/daemon-health.sh`、`bin/daemon-start.py`、`bin/daemon-swap.sh`、`bin/daemon-boot.sh`、`bin/post-swap-check.sh`（已裝且一致的列為 unchanged）；最後一行 `failed=0`。

```sh
bash $REPO/scripts/ops/ops-install.sh --repo $REPO --ref $SHA --dir $AGM --platform linux
echo "install_rc=$?"
```
預期：`install_rc=0`，最後一行 `failed=0`。

```sh
for f in daemon-guard.sh daemon-engine.sh daemon-health.sh daemon-start.py daemon-swap.sh daemon-boot.sh kick-common.sh post-swap-check.sh; do test -f $AGM/bin/$f || echo "MISSING $f"; done
echo installed-check-done
```
預期：只有 `installed-check-done`，沒有 `MISSING`。

ops-install 不會 reload systemd。`com.agm.daemon-boot.service` 的 `ExecStart` 仍指向 `bin/daemon-boot.sh`，所以不需要重載；只有 unit 檔本身改了才要 `systemctl --user daemon-reload`（本次沒有）。

## 4. 快照（DB 先 checkpoint，再 `.backup`）

```sh
SNAPDIR=$DATA/snapshots/pre-go-swap-${SHA:0:8}
mkdir -p "$SNAPDIR"
sqlite3 "$DB" "PRAGMA wal_checkpoint(TRUNCATE);"
sqlite3 "$DB" ".backup '$SNAPDIR/agents-manager.sqlite3'"
sqlite3 "$SNAPDIR/agents-manager.sqlite3" "PRAGMA integrity_check;"
sqlite3 "$SNAPDIR/agents-manager.sqlite3" "PRAGMA user_version;"
cp -p $REPO/target/release/agents-managerd "$SNAPDIR/agents-managerd.rust-${OLD_SHA:0:8}"
sha256sum "$SNAPDIR/agents-managerd.rust-${OLD_SHA:0:8}"
```
預期：checkpoint 輸出 `0|…|…`（第一個數字 0 表示沒有被占用）；`integrity_check` 為 `ok`；`user_version` 為 `124`；快照的 sha256 等於第 0 步的 `OLD_HASH` 的完整值（用 `shasum -a 256 $REPO/target/release/agents-managerd` 對照前 16 碼）。

快照不放 scratchpad 或 outbox；`$DATA/snapshots/` 留到換版驗收後由人決定去留。

## 5. 換版（Rust → Go）

```sh
bash $AGM/bin/daemon-swap.sh --sha $SHA --old $OLD_SHA --old-hash $OLD_HASH --owner $OWNER --checkout $REPO --approval $APPROVAL --engine go
echo "swap_rc=$?"
```
預期（日誌在 `$AGM/daemon-swap.log`）：

- `maintenance API identity: …`
- `binary sha ok: 內嵌 $SHA 符合核准的 $SHA`
- `new pid <N> engine=go`
- `session ok`、`healthz ok`
- `DONE .built=${SHA:0:8} pid=<N>`
- `swap_rc=0`

非 0 結束碼：3 前置檢查失敗（HEAD 不符、找不到新 binary）；5 換版前失敗，舊 daemon 已起回；7 health 失敗，已自動退回 Rust；9 缺 `--approval`；10 binary 內嵌 sha 不符或髒樹建置；11 找不到 daemon 或舊 binary 搬不回，要人工處理。

換版流程會先停掉舊 daemon：TERM 之後最多等 60 秒（`DAEMON_STOP_WAIT_SECS` 可覆寫），才會 KILL。

## 6. 驗證

```sh
bash $AGM/bin/daemon-engine.sh status --repo $REPO --data-dir $DATA --port 7788
cat $DATA/daemon.engine
cat $AGM/daemon-update.built
```
預期：`configured=go pids=<N> health=ok`；`go`；`${SHA:0:8}`。

```sh
bash $AGM/bin/post-swap-check.sh --port 7788 --data-dir $DATA --log $DATA/daemon.log --max-errors 0
echo "check_rc=$?"
```
預期：沒有 `FAIL` 行，`check_rc=0`。

```sh
bash $AGM/bin/daemon-boot.sh
echo "boot_rc=$?"
```
預期：`boot_rc=0`，`$AGM/daemon-boot.log` 最後一行為 `daemon 已在 127.0.0.1:7788 跑，不用起`。這一步只檢查，不會起第二顆（daemon 已在跑就直接結束）。

換版後 release-triage 的排程只呼叫 `$REPO/target/release/agents-managerd release-triage-check`（CLI，不起 daemon）。Rust binary 留在原處，Go CLI 也有同名子命令，所以不需要改排程。

## 7. 手動退回 Rust

Go 正常運作但要退回時，照下列指令。不需要 `--force`：

```sh
bash $AGM/bin/daemon-engine.sh rollback-rust --repo $REPO --data-dir $DATA --port 7788 --log $DATA/daemon.log --wait 60
echo "rollback_rc=$?"
```
預期：`rollback_rc=0`。之後：

```sh
bash $AGM/bin/daemon-engine.sh status --repo $REPO --data-dir $DATA --port 7788
cat $DATA/daemon.engine
cmp $SNAPDIR/agents-managerd.rust-${OLD_SHA:0:8} $REPO/target/release/agents-managerd && echo rust-identical
```
預期：`configured=rust pids=<N> health=ok`；`rust`；`rust-identical`。

輸出 `DB user_version=… 高於 Rust 支援的 …；加 --force 才強制退回` 時，表示 Go 已把資料庫升版。停下來找負責人，不要自行加 `--force`。此時 DB 要從第 4 步的快照還原，且必須先停掉所有 daemon。

守門拒絕（`守門拒絕 pid …`）時，選擇檔與執行檔都不會被改動。`無法停止既有 daemon pid …` 時，選擇檔會還原為退回前的內容。

## 8. 回報

回報下列資訊：`$SHA`、第 2 步的 sha256、第 5 步的 `DONE` 行、第 6 步的三組輸出、是否做了第 7 步、快照目錄 `$SNAPDIR`。

## 依據

- 隔離環境（臨時 HOME、隨機埠、真 Go、正式版 Rust 0.3.3）的端到端驗證：`scripts/ops/daemon-engine-e2e_test.sh`。
- 無回應時間（`/api/healthz` 連續取樣約每 20 毫秒，最長一段無 200 的時間），隔離環境三次重複的結果：
  - 換版成功（Rust → Go）：約 1.46 秒（三次中有一次 7.5 秒，原因未查）
  - 手動退回（rollback-rust）：約 1.40 至 1.47 秒
  - health 失敗自動退回：約 1.52 至 1.69 秒
  - 三者都以「停舊 daemon、起新 daemon、到 healthz 回 200」為主，正式主機的數字會不同，以第一次正式換版實測為準。
- 隔離環境端到端：33 項全綠（含無視 SIGTERM 的 Go 在 60 秒內自行結束、不被 KILL）。
