# Go 版 daemon 的路由接手與開關

Go daemon（`godaemon/`，預設 `127.0.0.1:7791`）擋在 Rust daemon（`--upstream`，預設 `http://127.0.0.1:7788`）前面：沒有登記的路由一律原樣反代給 Rust。SQLite 驅動、寫池守門、交易時間上限與雙行程壓測見 [GO-SQLITE.md](GO-SQLITE.md)。

## P2 路由群（`AM_GO_P2_GROUPS`）

`AM_GO_P2_GROUPS` 是逗號分隔的群組名（前後空白會去掉，大小寫要完全相符，不認得的名字沒有作用）。**預設全關**：未設時下表所有路由原樣轉 Rust。

| 群組 | 路由 | 需要 emitter | Rust 最低版本（含該 commit） |
|---|---|---|---|
| `lineage` | `POST /api/projects/{id}/lineage`、`…/advance`、`…/retire`、`…/claim`、`PATCH …/claim/{claim_id}`、`POST …/claim/{claim_id}/abandon` | 否 | — |
| `drafts` | `PUT /api/drafts/{key}` | 是（`draft_updated`） | `242d2ce95` |
| `prefs` | `PUT /api/identities/{name}/disabled`、`PUT /api/identities/{name}/agy-kickstart`、`PUT /api/kinds/{kind}/disabled` | 是（`identity_prefs_changed`、`agy_kickstart_prefs_changed`、`kind_prefs_changed`） | `242d2ce95`、`2c963c7df` |
| `readmarks` | `POST /api/bots/{id}/read` | 是（`bot_read_seen`、`bot_read`） | `242d2ce95`、`b98ebeecc` |
| `ledger` | `GET`／`POST /api/projects/{id}/ledger`、`PATCH …/ledger/{item_id}` | 寫入是（`ledger_updated`），`GET` 否 | `242d2ce95` |
| `outbox` | `GET /api/bots/{id}/outbox`、`GET`／`DELETE …/outbox/file`、`GET /api/bots/{id}/local-image` | 否 | — |
| `misc` | `PUT /api/model-mode`、`GET`／`POST /api/fs/dirs`、`GET /api/attachments/{id}` | 否 | — |

接線由 `cmd/agents-managerd-go/cmds_<套件>.go` 匯入套件完成。`p2_wiring_test.go` 的表是群組與路由的清單：新增寫入路由沒列進去、群組名不一致、群組沒開卻被 Go 接走，測試都會失敗。同一條路由登記兩次在啟動時 panic。受群組控制的讀取路由用 `deps.RouteGroup(pattern, group, access, handler)` 登記，群組沒開時在認證之前就轉 Rust；測試掃不出漏列的 `GET`，新增時要手動加進表。

P2 之前接手的唯讀路由不受這個開關控制，關掉群組不會把它們退回 Rust。

### 開啟前置條件

1. Rust daemon 的版本含上表的 commit。舊版仍會讓 Go 寫入成功，但 WS 事件送不到（只在 Go log 留 `WS emit failed`），其他瀏覽器不會同步。
2. 需要 emitter 的群組：Go 與 Rust 兩個行程設**同一個** `AM_GATEWAY_SECRET`，且 Go 的 `--upstream` 是 loopback。Go 沒有 emitter 時這些寫入原樣轉 Rust；Rust 沒設或值不同時 Go 偵測不到，事件會遺失。
3. 開之前驗 emit 通道（不推任何事件）：

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' --max-time 5 -X POST http://127.0.0.1:7788/internal/emit \
     -H "X-AM-Gateway-Secret: $AM_GATEWAY_SECRET" -d '{"kind":"probe"}'
   ```

   `400`＝通；`404`＝Rust 沒設 secret 或版本沒有這條路由；`403`＝secret 不符或版本缺 guard 修正。

4. 設 `AM_GO_P2_GROUPS=<群組,…>` 後啟動 Go 行程。client 要打 Go 的 port 才會經過 Go。

### 回滾

把群組從 `AM_GO_P2_GROUPS` 拿掉（或整個 unset），重啟 Go 行程。環境變數只在啟動時帶入，不重啟不會生效；Rust 不必重啟。兩邊寫同一個 DB，沒有資料要搬回。

### 合約測試

`godaemon/contract/run-p2-contract.sh`（Linux；不在 `check.sh` 裡，改 P2 路由或 Rust 對應端點後手動跑）起兩個相同的隔離 Rust 測試 daemon，一個直打、一個前面擋 Go，分別在群組全開與全關下比：

- scope matrix 每條路由以 bot、child、無憑證送出，使用者送全部 `GET` 與 P2 寫入，比狀態碼與 `error`／`reason`。使用者對非 P2 路由的寫入不送（會在測試機上做真的事）。唯一允許的差異是 `/internal/*`：Go 固定 404 不轉發。
- 每個群組的寫入序列比狀態碼、回應、WS 事件與全部資料表；全開時請求不得轉到 Rust，全關時必須全部轉到 Rust。

新增 P2 路由要同時加進 `p2_matrix_linux_test.go` 的 `p2Routes` 與 `p2_writes_linux_test.go` 的 `writeSteps`。

## 接手的共通規則

Go 接手的寫入路由一律用 `deps.RouteWrite(method, pattern, group, access, handler)` 登記：群組未開或非使用者請求原樣轉 Rust；接手前先經反代探 Rust 的 `GET /api/healthz`，非 200 就把那個回應（狀態碼、body、`Retry-After`、`Content-Type`）原樣回給呼叫端，不進 handler。Rust 啟動中因此回與 `startup_readiness` 相同的 503，Rust 沒起來回反代的 502。

每次寫入都探一次、不快取：寫入是使用者操作等級的低頻，換到 Rust 重啟後沒有過期狀態。探測與寫入之間 Rust 剛好重啟的窗口沒有處理。讀取路由不經這道閘。

Go 只處理 UI token 使用者；bot、child、service 的請求原樣轉 Rust（`outbox` 的路由是 `UserOnly`，非使用者的非 child 請求由 Go 拒絕）。寫入路由共用同一個寫池（`db.SharedRW`），body 解析共用 `internal/api/axumjson`；axum `Json` 擷取器可能拒絕的 body（含不認得的欄位、重複欄位、陣列形式、超過 2 MiB）一律轉 Rust。

`/internal/emit` 的請求帶 gateway secret 但不帶 `X-AM-Client-Addr`，Rust 的 `external_access::guard` 對這條路徑沿用真實連線位址；其他路徑仍把這種請求當外部連線。emit 在 commit 之後送，失敗不回滾。

## 各群組的行為

以下只列共通規則之外的部分。

### lineage

另外轉 Rust：Go 無法確定 chrono 是否接受的 `last_api_at`；`create`／`advance` 的 session 屬於某顆 bot、其身份不在 `config.toml`（shell alias 身份只有 Rust 的偵測快取知道）。

Go 回寫 rollout token 時不更新 Rust 的記憶體讀數（`prompt_cache::record_session_total`），由 Rust 的週期讀取補上。

### drafts

bot／專案／shell pane 刪除時清草稿仍由 Rust 做。

### readmarks

Go 寫 `bot_reads`。commit 後依序送 `bot_read_seen`（Rust 的 Web Push 已讀處理，標記沒前進也送）與 `bot_read`（只在標記前進時）。`at` 只接受大寫 `T`／`Z`、秒數 00–59 的 RFC 3339；其他寫法（含無法解析的值）轉給 Rust 判斷。

### ledger

資料層在 `internal/ledger`。bot 的讀寫權限判斷仍在 Rust；承辦人必須是專案管理入口的檢查在寫入交易內做。寫入後逐項推 `ledger_updated`。

另外轉 Rust：

- axum `Query` 擷取器可能拒絕或解讀不同的 query。
- 回應可能需要 `deploy_state` 的情形（要看 Rust 的建置 sha 與 repo）：列出的項目裡有 `answered` 且帶 `deploy_sha` 或交付文字含 sha 的；`PATCH` 的結果會成為這種項目時，在交易內放棄、什麼都不寫再轉。
- 未知狀態的錯誤訊息含 Go 無法照 Rust `Debug` 格式引號化的字元。

收件、孤兒回收、代班改派、提醒仍由 Rust 寫同兩張表；Go 的寫入交易是 `BEGIN IMMEDIATE`，更新帶 `version` 條件。

### outbox

Go 只處理本機專案的 bot。遠端主機、分享 bot 與有 agy 圖片的清單、agy 圖片路徑，以及任何 Go 讀不到或不確定的情形都轉 Rust。

### misc

`fs/dirs` 只處理本機；遠端主機、axum 可能解讀不同的 query 與 body 轉 Rust。OS 錯誤訊息由 `internal/rustio` 照 Rust `std::io::Error` 的顯示格式組出。

## 入口

對外存取是否開著，以 Rust 實際狀態為準（`access.Guard`）：非純 loopback 的請求才向 `--upstream`（限 loopback）查 `GET /api/settings/external-access` 的 `available`，不讀 `config.toml`；查不到就當關閉，所以 Rust 啟動中的 LAN 請求在 Go 是 403。空的 `Host` 回 `bad origin`（Go 分不出「沒帶」與「帶空值」，HTTP/1.0 沒帶 `Host` 也一併拒絕）。UI token 在啟動時載入，重生後要重啟 Go。

路徑含字面 `.`、`..` 或空段（`ServeMux` 會回 307 的那些）不進 Go 的路由與靜態檔，整個請求原樣轉 Rust（#2405），順序在 request target 檢查與 `/internal/*` 404 之後。反代遇到 Go 認為需要編碼的位元組只編那幾個，不重編整條路徑（`%2F` 保持原樣）。

Go 入口（`server.New`）對 Rust 的 URI 解析器不收的 request target 先回 400：未編碼的 `<` `>`、DEL、非 UTF-8、path 裡的反引號、query 裡的 `"`；未編碼的 `#` 也回 400（Rust 會截掉後段，Go 取較嚴格的一邊）。
