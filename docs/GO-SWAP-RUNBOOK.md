# Rust → Go 換版與退回：照表操作

本文件是正式換版的逐步指令。每步的預期輸出已在 3060 隔離環境（臨時 HOME、隨機埠、真 Go 與正式版 Rust 0.3.3 執行檔、真守門）逐條跑過，見 `scripts/ops/daemon-engine-e2e_test.sh`。正式主機執行前先確認 `docs/GO-CUTOVER-READS.md` 的「後面幾批的切換限制」全部已解。

下列路徑以正式主機為準。`$REPO` 必須是有 `.git` 的 checkout，HEAD 就是核准的 commit。

```sh
REPO=/home/ubuntu/project/agents-manager
DATA=$HOME/.config/agents-manager
AGM_DIR=$HOME/.config/agents-manager/supervisor/AGM
SHA=<核准的完整 commit sha>
OLD_SHA=9cba06c519dff52773ed8cce213fe2d05b8b934b
APPROVAL=<核准單號>
OWNER=<換版者 agent 名>
```

## 0. 換版前確認（只讀）

```sh
git -C "$REPO" status --porcelain
```
預期：沒有輸出。

```sh
git -C "$REPO" rev-parse HEAD
```
預期：等於 `$SHA`。不等就停。

```sh
git -C "$REPO" cat-file -e "${OLD_SHA}^{commit}" && echo old-ok
```
預期：`old-ok`。缺少就停（守門會以此判斷是否降版）。

```sh
bash "$REPO/scripts/ops/daemon-engine.sh" status --repo "$REPO" --data-dir "$DATA" --port 7788
```
預期：`configured=rust pids=<一個 pid> health=ok`。`pids` 不是一個 pid 就停。

```sh
OLD_HASH=$(shasum -a 256 "$REPO/target/release/agents-managerd" | cut -c1-16); echo "$OLD_HASH"
```
預期：一行 16 碼十六進位。記下來給第 3 步。

## 1. 建置 Go（不動正式 daemon）

```sh
cd "$REPO" && bash scripts/ops/go-daemon-build.sh --repo "$REPO" --out "$REPO/target/release/agents-managerd-go" --build-web --require-clean
```
預期：結束碼 0。失敗就停，不換版。

```sh
"$REPO/target/release/agents-managerd-go" --version | head -1
```
預期：`agents-managerd-go go1.27.4 <SHA>`（`<SHA>` 等於 `$SHA`，且沒有 `-dirty`）。

## 2. 快照

```sh
mkdir -p "$HOME/agm-snapshots/$(date +%Y%m%d-%H%M%S)" && SNAP=$(ls -td "$HOME"/agm-snapshots/*/ | head -1)
cp -p "$REPO/target/release/agents-managerd" "${SNAP}agents-managerd.rust-${OLD_SHA:0:8}"
cp -p "$DATA/agents-manager.sqlite3" "${SNAP}agents-manager.sqlite3.pre-swap"
```
預期：兩個檔案存在於 `$SNAP`。`swap` 本身也會做 DB 備份（`$DATA/agents-manager.sqlite3.bak-<時間>`）與舊執行檔備份（`*.bak-$OLD_SHA`），這一步是額外留一份。

## 3. 換版（Rust → Go）

```sh
bash "$REPO/scripts/ops/daemon-swap.sh" --sha "$SHA" --old "$OLD_SHA" --old-hash "$OLD_HASH" --owner "$OWNER" --checkout "$REPO" --approval "$APPROVAL" --engine go
echo "rc=$?"
```
預期（日誌在 `$AGM_DIR/daemon-swap.log`）：
- `binary sha ok: 內嵌 <SHA> 符合核准的 <SHA>`
- `new pid <N> engine=go`
- `session ok`、`healthz ok`
- `DONE .built=<SHA 前 8 碼> pid=<N>`
- `rc=0`

失敗時 `swap` 會自動退回 Rust（日誌有 `ROLLBACK requested: ...`），不需要再手動做第 5 步。非 0 結束碼的意思：3 前置檢查失敗、5 換版前失敗（舊 daemon 已起回）、7 健康檢查失敗且已退回、9 缺 `--approval`、10 binary sha 不符、11 找不到 daemon 或舊 binary 搬不回。其中 11 代表 daemon 可能沒起來，要人工處理。

## 4. 驗證

```sh
bash "$REPO/scripts/ops/daemon-engine.sh" status --repo "$REPO" --data-dir "$DATA" --port 7788
```
預期：`configured=go pids=<N> health=ok`。

```sh
curl -sf http://127.0.0.1:7788/api/healthz >/dev/null && echo healthz-ok
cat "$DATA/daemon.engine"
cat "$AGM_DIR/daemon-update.built"
```
預期：`healthz-ok`、`go`、`<SHA 前 8 碼>`。

## 5. 手動退回 Rust（Go 正常時）

```sh
bash "$REPO/scripts/ops/daemon-engine.sh" rollback-rust --repo "$REPO" --data-dir "$DATA" --port 7788 --log "$DATA/daemon.log" --wait 60
echo "rc=$?"
```
預期：`rc=0`；之後 `status` 為 `configured=rust pids=<N> health=ok`，`cat "$DATA/daemon.engine"` 為 `rust`。

若輸出 `DB user_version=… 高於 Rust 支援的 …；加 --force 才強制退回`，表示 Go 已把資料庫升版，Rust 開不了。停下來找負責人，不要自行加 `--force`。

`rollback-rust` 的守門拒絕（`守門拒絕 pid …`）時，選擇檔與執行檔都不會被改動；`無法停止既有 daemon pid …` 時選擇檔會還原。

Rust 執行檔在退回後應與第 2 步的快照逐位元組相同：

```sh
cmp "${SNAP}agents-managerd.rust-${OLD_SHA:0:8}" "$REPO/target/release/agents-managerd" && echo rust-identical
```
預期：`rust-identical`。

## 6. 回報

回報：`$SHA`、第 3 步完整日誌行、第 4 步三行輸出、有沒有做第 5 步、第 2 步快照的路徑。

## 依據

- 3060 隔離 E2E：換版成功、健康失敗自動退回、改名 `.prev-*` 後退回、Go 卡住不監聽時退回、手動退回、開機依選擇檔起引擎，共 28 項綠（`daemon-engine-e2e_test.sh`）。
- 守門突變檢查：把「沒有監聽者就拒絕」改掉，卡住情境紅 3 項。
- 未涵蓋：換版途中 Go 卡住不監聽（`swap` 內的 `/api/session` 30 秒逾時退回）只在真守門的 engine 層驗過，沒有用真 Go 在 swap 內重現。
