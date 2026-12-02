# CI 加速第二批 B 線：實測（2026-12-02）

資料：`ubuntu-ci` 的 commit status 2026-11-13～12-02（507 輪有結果，其中 401 輪跑了 daemon 段、找得到前一次成功基準）、
本機最近 31 輪 log、`daemon-update.log` 2026-11-13 起的每一輪、GitHub Release 兩輪 log。沒有觸發任何 GitHub 建置。

## 1. daemon 選測（影子回放，未切換）

做法：對每一輪，取「上次 daemon 綠的 SHA → 這輪 SHA」的差異，在該 SHA 的樹上跑現行的 `ci-daemon-filters.sh`／
`ci-changed-parts.sh`，看會選哪些測試；再比對那一輪真的紅的測試選不選得到。當時版本與現行版本的規則對紅燈的命中結果相同。

紅燈 56 輪＝30 件（連續同一條算一件；11-13 最早的 5 輪沒有前一次成功基準，不算）。按「後來怎麼變綠」分：

| 類別 | 件數 | 現行 `changed` 規則 |
|---|---|---|
| 真回歸，紅在 cargo 測試或編譯 | 9 | **漏 7**、選中 2（一件編譯失敗、一件測試） |
| 真回歸，紅在 `ci-daemon-filters_test.sh` | 4 | 這支一律跑，抓得到 |
| 間歇紅（下一輪沒改相關檔就綠，或事後以間歇紅結案） | 17 | 不影響結論；多數選不到 |

漏掉的 7 件：

| SHA | 紅的測試 | 改的地方 | 等到下一次全跑 |
|---|---|---|---|
| a7d53148e | `message_translate::cost_tests::…` | `api_bot/pricing.rs`＋crates | 60.7 小時、41 輪 |
| da742a64c | `lifecycle::claude_resume_menu::…`（5 條，只留得下第一條的名字） | `am-base/composer_parse.rs` | 7.1 小時、7 輪 |
| 354fac14c | `lifecycle::setup::codex_stop_args_tests::…` | `am-base/codex_hook.rs` | 5.4 小時、13 輪 |
| 5ee6d3ef2 | `api_kind_guard_tests::…` | `am-lifecycle`（搬測試） | 0.4 小時、1 輪 |
| d3880bd24 | `am-supervisor` 測試編譯失敗 | `am-base/quota.rs`、`am-core` | 5.5 小時、12 輪 |
| 88e23f53b | `api_route_methods_match_documented_inventory` | `api.rs`、`am-base/tools.rs` | 0.4 小時、1 輪 |
| d52d55d95 | `lifecycle_tests::agy_images::…` | `am-base/agy_images.rs` | 1.4 小時、3 輪 |

**為什麼幾乎都漏**：bot 推之前已經跑過同一套 `check.sh changed`，選得到的紅燈在推之前就修掉了，進到 CI 的剛好是它選不到的。
CI 用同一套規則再選一次，對這類回歸沒有新增的防護。`da742a64c` 是產品行為回歸（正常輸入被當成空框），其餘是測試期望、守門或測試編譯。

### 防線的效果

| 規則 | 仍跑全套的輪數 | 7 件漏網 | 非全套輪選中的測試比例 |
|---|---|---|---|
| P0 現行 `changed` 規則 | 108／401（27%） | 漏 7 | 中位 7.3%、平均 12.5% |
| P1b＋`am-base`／`am-core`／`am-ports`／`am-config` 有改就全跑 | 242／401（60%） | 漏 1 | 中位 2.0%、平均 5.6% |
| P1＋任何 `crates/` 有改就全跑 | 297／401（74%） | 漏 0 | 中位 1.7%、平均 5.1% |

### 估計省下的時間

近 24 輪 daemon 綠燈的中位數：整段 926 秒，其中 `agents-managerd` 編譯 282、測試 365、crates 編譯 66、crates 測試 66、
windows-gnu 45。選測省不掉 `agents-managerd` 的編譯與 windows-gnu，一輪大約省 330～450 秒。時間按測試條數比例估，沒有逐條耗時
（A 線在量），也沒有實跑選測版。

- P0：73% 的輪次省，平均每輪約 240～330 秒，代價是上面 7 件。
- P1：26% 的輪次省，平均每輪約 85～115 秒（約 10%）。一天約 20 輪，合計約 30～40 分鐘。

### 建議：不切換

1. 現行規則（P0）不能當 CI 的綠燈：20 天會漏 7 件，最久 60 小時才被全套撞到，中間的 SHA 會被自動部署當成綠的。
2. P1 沒有漏已知的 7 件，但只省約 10%；零漏只有 7 件樣本，而且規則是看過這 7 件之後才訂的。
3. A 線與第一批把 365 秒的測試壓短之後，選測能省的會一起變少，等那邊結果再決定。

使用者若仍要切換，最少要有這些防線：

- 任何 `crates/`、`Cargo.*`、`.cargo/`、`testing.rs`、`__all__` 或分類不明就跑全套；選到 0 條也跑全套。
- 跨模組守門一律跑：`daemon/tests/` 的 API 清單、`api_kind_guard_tests`、`bot_scope_matrix`、`ws_event_docs_tests`、
  `timestamp_compat_tests`、`scratch_leak_guard`、schema 指紋、`ci-daemon-filters_test.sh`。
- 選測綠另開 context（例 `ubuntu-ci-fast`），**不更新** `part-success/daemon` 與 `full-success-sha`；選測的比較基準永遠是上次全套綠的 SHA，
  漏掉的改動才不會因基準前進而離開比較範圍。
- 每日全套（現有 `AGM_CI_FULL_INTERVAL`）、發版前全套；全套紅時回頭把兩次全套之間的 SHA 標紅。
- 自動部署只認全套的 `ubuntu-ci`。這樣一來選測只給推的人早一點的訊號，而現行規則是推完不等 CI，實際受益很小。

## 2. 部署鎖讓路

`daemon-update.lock` 從 kick 開始握到換版結束，CI 看到鎖就整輪等。2026-11-25～12-02 有動作的 416 輪：

| 階段 | 中位 | p90 | 合計 |
|---|---|---|---|
| 挑 SHA（所有輪次，含沒事做的） | 1 秒 | 2 秒 | 2762 秒 |
| web 建置（128 輪） | 30 秒 | 41 秒 | 4110 秒 |
| `cargo build --release`（128 輪） | 412 秒 | 622 秒 | 54677 秒 |
| 等換版窗口＋換版（416 輪） | 176 秒 | 178 秒 | 53515 秒 |

約一半的握鎖時間沒有在編譯，其中 239 輪是等不到窗口、約 3 分鐘後放棄。12-02 有等到鎖的 11 輪 CI 合計等 3830 秒：
2202 秒落在 cargo，1635 秒落在等窗口與換版（6 輪整段都是後者）。

改動（`b2031ac03`）：kick 建完後在鎖目錄寫 `phase`＝`swap`，CI 看到就不再等。依當天的資料回推，等待會從 3830 秒降到約 2200 秒；
這是用 log 回推，不是上線後的實測。

- 不會多出搶編譯：建置階段照舊讓路；沒有 `phase` 檔（舊 kick、disk-gc）一律當成建置中。
- 部署挑 SHA 的條件沒有動，仍只挑 `ubuntu-ci` success。
- 測試：`ubuntu-ci_test.sh`、`daemon-update-kick_test.sh` 全過；同一批新測試對舊腳本會紅。
- 生效：kick 要等 `ops-install` 把新版裝進 `bin/`，CI 腳本合流後下一輪就生效，先後順序不影響安全。

「讓路期間先跑 ob／ops／web」還在量，有結果再補，這次沒有提交。

## 3. release.yml 在 main 預熱快取：不建議

`rust-cache` 只存依賴，不存 workspace 自己的 crate。從 v0.3.0 與它之前那次手動建置的 log 看，依賴在前段就編完，之後都是本專案的
crate 與 thin LTO：

| 平台 | 建置總長（兩輪） | 第一個 workspace crate 開始 | 最後一個依賴開始 |
|---|---|---|---|
| Windows | 1256／1203 秒 | 152／148 秒 | 225／224 秒 |
| macOS | 1178／1221 秒 | 103／115 秒 | 173／188 秒 |
| Linux x86_64 | 705／633 秒 | 73／63 秒 | 115／98 秒 |
| Linux arm64 | 529／648 秒 | 49／53 秒 | 76／83 秒 |

- 能省的：決定發版總長的是 Windows（22.7 分），依賴全中也只省約 2.5～3.7 分，還要扣掉還原快取的時間（推測 0.5～1 分）。
  原本期待的 23→9 分做不到。
- 多花的：預熱一輪四台共約 66 runner 分鐘，換回一次發版各台合計約 5～9 分鐘。
- 命中率：11-01 起 `Cargo.lock` 改了 12 次，完整 key 幾乎每次都不中，靠前綴還原舊快取，大部分依賴仍可用；快取 7 天沒人讀會被清掉，
  而 v0.2.0 到 v0.3.0 隔 11 天，所以只在發版前一天內預熱才有用。命中率沒有實測。
- 唯一不多花分鐘的作法：v0.2.0、v0.3.0 發版前本來就手動跑過一次 Release；那次若在 main 上跑，加一行 `rust-cache` 就順便預熱。
  收益約 2～3 分，留給使用者決定，這次沒有改。

## 4. web shard 均衡：不做

15 輪 log 的中位數：最慢 shard 43.4 秒、八桶平均 30.8 秒，完美均衡最多省 15.4 秒。web 段中位約 80 秒，含 daemon 的一輪約 15 分鐘，
占比不到 2%，不值得多維護一份分桶表或改變同一個程序裡測試檔的順序。
