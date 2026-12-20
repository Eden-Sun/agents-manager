# Go 版 daemon 的路由接手與開關

Go daemon（`godaemon/`）是正式版，只有 `--live`（含 `serve`）與 `--shadow-db` 兩種模式。舊的前門模式（擋在 Rust 前面、沒登記的路由反代給 Rust，旗標 `--upstream`、`--web`）與 `AM_GO_READ_ROUTES` 已移除；不帶這兩個模式旗標啟動會直接拒絕。下面提到前門、`--upstream` 或轉 Rust 的段落是歷史紀錄，只剩影子回放工具（`cmd/shadow-replay`）還會用到 P2 群組。SQLite 驅動、寫池守門、交易時間上限與雙行程壓測見 [GO-SQLITE.md](GO-SQLITE.md)。

## 執行檔命令列相容性

Rust 入口原在 `daemon/src/main.rs`、旗標定義在 `daemon/src/cli.rs`（Rust 樹已自 main 刪除，本表為相容歷史紀錄）。Go 由 `cmd/agents-managerd-go` 派發。

| Rust 子命令 | Rust 旗標與位置參數 | Go 現況 |
|---|---|---|
| `serve` | `--config`、`--dev-watch-all-panes` | Go 收 `serve [--config <path>]`，走 `--live` 路徑；資料目錄＝設定檔所在目錄（同 Rust），port 讀設定的 `listen`，拿不到 `daemon.lock` 時以 `fatal:` 結束碼 1。檔名非 `config.toml` 或設定檔不存在時拒絕。`--dev-watch-all-panes` 尚未實作，會以結束碼 2 拒絕。`--shadow-*` 在 `serve` 下不被接受。不帶任何參數執行時，Linux／macOS 印用法、結束碼 2（同 Rust）；Windows 等同 `serve`（雙擊啟動：就緒後開瀏覽器，已有自己的 daemon 在執行就只開瀏覽器，失敗時印錯誤並等 Enter 後回 1，`AM_NO_BROWSER` 有值時不開瀏覽器）。只帶旗標（`--port`、`--upstream`、`--web` 等）的前門模式仍是舊行為。 |
| `hook` | provider、`--bot`、`--token`、`--port`、`--data-dir`、`--event`、尾端 payload | Go 收相同執行參數，另有 `--env-file`。一般事件回 0 且 stdout 空，工具守門事件可輸出決策。Codex 取最後一個尾端參數。HTTP 送出上限 2 秒、總預算 2.5 秒，讀到回應標頭即判斷狀態。 |
| `statusline` | `--bot`、`--token`、`--port`、`--data-dir` | Go 收相同旗標，並保留使用者狀態列輸出。Unix 執行回 0，預算 1.9 秒。Windows 印 `unsupported_on_windows: statusline command` 並回 0；Windows 的 Claude 設定不安裝 `statusLine`，所以不會被呼叫。 |
| `remote-cargo` | `--config`、`--data-dir`、`--cwd`、`--host`、`--list-hosts`、`--engine`、尾端 Cargo 參數 | Go 收相同旗標。列主機每行一筆，轉回本機用 125。真主機 offload 與 Blaze 的逐項行為尚待切換驗證。 |
| `herdr-update-check` | `--installed`、`--latest`、`--changelog-file`、`--last-notified` | Go 收相同旗標。成功回 0 並輸出單行 JSON，版本或檔案錯誤回 2。 |
| `release-triage-check` | `--kind`、`--since`、`--to`、`--json`、`--installed`、`--db`、`--feed-file` | Go 收相同旗標。正式帳本 opener 尚未接上，命令回 1 與錯誤 JSON。Rust 未指定 `--db` 時可使用預設資料目錄，Go 目前需要 `AM_DATA_DIR`。 |

Rust 同時提供頂層 `-V/--version`、`-h/--help` 與 `help [子命令]`。Go 尚未提供頂層版本旗標與完整 clap 說明輸出。既有本機 hook 和 statusline 保留了絕對執行檔路徑、port 與資料目錄。Go 接手同一路徑及 port 時，可沿用其 argv；只換到新路徑或新 port 時，需重新產生設定。Cargo shim 使用 `AM_DAEMON_EXE`，既有 pane 也會沿用啟動時的值。

## P2 路由群（`AM_GO_P2_GROUPS`）

`AM_GO_P2_GROUPS` 是逗號分隔的群組名（前後空白會去掉，大小寫要完全相符，不認得的名字沒有作用）。**預設全關**：未設時下表群組不由 Go 回應（`ws` 見 `/ws` 段），live 模式回 404。

| 群組 | 路由 | 需要 emitter | Rust 最低版本（含該 commit） |
|---|---|---|---|
| `lineage` | `POST /api/projects/{id}/lineage`、`…/advance`、`…/retire`、`…/claim`、`PATCH …/claim/{claim_id}`、`POST …/claim/{claim_id}/abandon` | 否 | — |
| `drafts` | `PUT /api/drafts/{key}` | 是（`draft_updated`） | `242d2ce95` |
| `prefs` | `PUT /api/identities/{name}/disabled`、`PUT /api/identities/{name}/agy-kickstart`、`PUT /api/kinds/{kind}/disabled` | 是（`identity_prefs_changed`、`agy_kickstart_prefs_changed`、`kind_prefs_changed`） | `242d2ce95`、`2c963c7df` |
| `readmarks` | `POST /api/bots/{id}/read` | 是（`bot_read_seen`、`bot_read`） | `242d2ce95`、`b98ebeecc` |
| `ledger` | `GET`／`POST /api/projects/{id}/ledger`、`PATCH …/ledger/{item_id}` | 寫入是（`ledger_updated`），`GET` 否 | `242d2ce95` |
| `outbox` | `GET /api/bots/{id}/outbox`、`GET`／`DELETE …/outbox/file`、`GET /api/bots/{id}/local-image` | 否 | — |
| `misc` | `PUT /api/model-mode`、`GET`／`POST /api/fs/dirs`、`GET /api/attachments/{id}` | 否 | — |
| `misc-reads` | `GET /api/models`、`/api/mem`、`/api/mem/processes`、`/api/judge/settings`、`/api/judge/shadow`、`/api/quota`、`/api/push/vapid-key`、`/api/push/subscriptions`、`/api/push/settings` | 否 | — |
| `updates-read` | `GET /api/changelog`、`GET /api/upstream-updates` | 否 | — |
| `quota` | `POST /api/quota/probe`、`POST /api/quota/reset-credit/use`、`PUT`／`DELETE /api/quota/reset-credit/snooze` | 否（`quota_updated` 走 Go 的事件匯流排） | — |
| `ai-api` | `GET`／`PUT /api/claude-api/settings`、`…/cap`、`GET …/ledger`、`GET …/balance`、`PUT …/balance-anchor`、`GET`／`PUT /api/openai-api/settings`、`GET …/balance`、`PUT …/balance-anchor`、`GET`／`PUT /api/voice-output/settings`、`GET`／`POST /api/changelog/translation`、`GET`／`POST /api/claude-update/review` | 否（分析完成的 `supervisor_changed` 走 Go 的事件匯流排） | — |
| `rewind` | `POST /api/bots/{id}/rewind` | 是（`messages_rewound`） | P3-5h |
| `schedules` | `POST /api/projects/{id}/schedules`、`…/schedules/rebind`、`PATCH`／`DELETE /api/schedules/{id}`、`POST /api/schedules/{id}/run` | 是（`schedules_changed`、`schedule_notice`） | 待定（本段未查 Rust 版本） |
| `github` | `POST /api/projects/{id}/github/refresh`、`GET …/submodules`、`GET …/issues`、`GET …/issues/{number}` | 否（`refresh` 的 `project_changed` 走 Go 的事件匯流排，見下） | — |
| `peers` | `GET /api/projects/{id}/peers` | 否 | — |
| `ai-text` | `POST /api/messages/{id}/translate`、`…/translate-report`、`POST /api/messages/{id}/speech`、`POST /api/pending-questions/translate`、`POST /api/bots/{id}/voice/transcriptions` | 否 | — |
| `herdr-maintenance` | `GET /api/supervisor/herdr-maintenance`、`POST …/open`、`POST …/end`、`POST /api/services/herdr-upgrade/notify`、`POST /api/services/herdr-upgrade/resume/{id}` | 否 | — |
| `misc-writes` | `POST`／`DELETE /api/push/subscriptions`、`POST /api/push/test`、`PUT /api/push/settings`、`POST /api/push/presence`、`PUT /api/judge/settings`、`POST /api/judge/collision-check`、`POST /api/mem/processes/kill`、`GET /api/mem/processes/pane`、`GET /api/codex/stop-hook`、`POST /api/codex/stop-hook/trust` | 否（`mem_updated` 走 Go 的事件匯流排，見下） | — |
| `build-remote` | `GET`／`PUT /api/build/remote`、`POST /api/build/remote/test`、`POST /api/build/remote/install-toolchain` | 否 | — |
| `share` | `GET`／`POST /api/bots/{id}/share`、`POST /api/bots/{id}/share/rotate` | 否（`bot_share_changed` 走 Go 的事件匯流排，見下） | — |
| `panes` | `POST /api/panes/{id}/adopt`、`…/close`、`…/focus`、`PUT …/alias`、`POST /api/pane-authorize` | 否（`panes_changed` 走 Go 的事件匯流排） | — |
| `bot-ops` | `POST /api/bots/{id}/fork`、`…/restore`、`…/credential/rotate`、`…/pane/move-to-tab`、`PUT …/role`（同路徑其他方法回 405） | 否（`bot_changed`、`project_changed` 走 Go 的事件匯流排） | — |
| `build` | `GET /api/build-slots`、`POST /build-slots/acquire`、`POST /build-slots/release`、`POST /build-slots/renew` | 待查 | 未查 |
| `cclass` | `DELETE /api/bots/update-restart`、`DELETE /api/hosts/{name}/shell-identities/{identity}`、`DELETE /api/hosts/{name}/shells/{pane_id}`、`GET /api/hosts/{name}/shells`、`GET /api/hosts/{name}/shells/{pane_id}/login`、`GET /api/hosts/{name}/shells/{pane_id}/stream`、`GET /api/hosts/{name}/shells/{pane_id}/terminal`、`GET /api/settings/auto-update`、`GET /api/settings/external-access`、`GET /api/settings/time-zone`、`POST /api/bots/update-restart`、`POST /api/bots/{id}/promote`、`POST /api/hosts/{name}/shells`、`POST /api/hosts/{name}/shells/{pane_id}/keys`、`POST /api/hosts/{name}/shells/{pane_id}/login/code`、`POST /api/hosts/{name}/shells/{pane_id}/text`、`POST /api/order`、`PUT /api/settings/auto-update`、`PUT /api/settings/external-access`、`PUT /api/settings/time-zone` | 待查 | 未查 |
| `core` | `DELETE /api/bots/{id}`、`DELETE /api/projects/{id}`、`GET /api/bots/{id}/api-usage`、`GET /api/bots/{id}/api_fresh_target`、`GET /api/bots/{id}/composer-draft`、`GET /api/bots/{id}/pending-question`、`GET /api/bots/{id}/terminal`、`GET /api/bots/{id}/turns/{turn_id}/api-timeline`、`GET /api/healthz`、`GET /api/relay-requests`、`GET /api/relay/resolve`、`GET /api/search/messages`、`GET /api/session`、`GET /api/state`、`PATCH /api/bots/{id}`、`PATCH /api/projects/{id}`、`POST /api/bots/{id}/abort`、`POST /api/bots/{id}/api-session/retire`、`POST /api/bots/{id}/attachments`、`POST /api/bots/{id}/compact`、`POST /api/bots/{id}/interrupt`、`POST /api/bots/{id}/keep-warm/skip`、`POST /api/bots/{id}/keys`、`POST /api/bots/{id}/login`、`POST /api/bots/{id}/low-priority`、`POST /api/bots/{id}/member`、`POST /api/bots/{id}/prompt`、`POST /api/bots/{id}/recheck-status`、`POST /api/bots/{id}/restart`、`POST /api/bots/{id}/send-queued-now`、`POST /api/bots/{id}/start`、`POST /api/bots/{id}/stop`、`POST /api/bots/{id}/suggestion/accept`、`POST /api/bots/{id}/text`、`POST /api/projects`、`POST /api/projects/{id}/bots`、`POST /api/projects/{id}/members`、`POST /api/turns/{id}/abandon`、`POST /api/turns/{id}/withdraw`、`POST /hook/{provider}`、`POST /relay/announce`、`POST /relay/kids`、`POST /relay/pane`、`POST /relay/spawn/abort`、`POST /relay/spawn/begin`、`POST /relay/spawn/claim`、`POST /relay/spawn/finish` | 待查 | 未查 |
| `deploy` | `GET /api/deploy/status`、`POST /api/deploy/now`、`POST /api/deploy/wait/dismiss`、`POST /api/deploy/wait/escalate`、`POST /api/services/daemon-swap/probe/{id}`、`POST /api/services/daemon-swap/restart-window` | 待查 | 未查 |
| `hostchain` | `POST /api/bots/restart-idle`、`POST /api/hosts/{name}/agy/install`、`POST /api/update-chain` | 待查 | 未查 |
| `hostcrud` | `DELETE /api/hosts/{name}`、`GET /api/hosts/{name}/baseline/backups`、`GET /api/hosts/{name}/baseline/plan`、`POST /api/hosts`、`POST /api/hosts/{name}/baseline/apply`、`POST /api/hosts/{name}/baseline/restore`、`POST /api/hosts/{name}/reconnect`、`POST /api/hosts/{name}/tools/refresh` | 待查 | 未查 |
| `hostgh` | `GET /api/hosts/{name}/gh`、`POST /api/hosts/{name}/gh/cancel`、`POST /api/hosts/{name}/gh/login` | 待查 | 未查 |
| `hostherdr` | `GET /api/integration-updates`、`POST /api/hosts/{name}/herdr-integration`、`POST /api/hosts/{name}/herdr-update` | 待查 | 未查 |
| `hostidentity` | `DELETE /api/identities/{name}`、`GET /api/hosts/{name}/identities/sync-plan`、`POST /api/hosts/{name}/identities/sync`、`POST /api/identities` | 待查 | 未查 |
| `hostlogin` | `POST /api/hosts/{name}/agy/logout`、`POST /api/hosts/{name}/identities/{identity}/login`、`POST /api/hosts/{name}/identities/{identity}/logout`、`POST /api/hosts/{name}/identities/{identity}/recheck`、`POST /api/hosts/{name}/kinds/{kind}/logout`、`POST /api/hosts/{name}/kinds/{kind}/prelogin-update`、`POST /api/hosts/{name}/tools/install` | 待查 | 未查 |
| `hostupdate` | `POST /api/hosts/{name}/cli-update` | 待查 | 未查 |
| `preview` | `DELETE /api/bots/{id}/preview`、`GET /api/bots/{id}/preview`、`POST /api/bots/{id}/preview`、`POST /api/bots/{id}/preview/ticket` | 待查 | 未查 |
| `projgit` | `GET /api/projects/{id}/git`、`POST /api/projects/{id}/git/commit`、`POST /api/projects/{id}/git/pull`、`POST /api/projects/{id}/git/push` | 待查 | 未查 |
| `release-triage` | `POST /api/release-triage/auto`、`POST /api/release-triage/dispatched`、`POST /api/release-triage/publish`、`POST /api/release-triage/verdicts` | 待查 | 未查 |
| `supervisor` | `GET /api/supervisor`、`GET /api/supervisor/build-inputs`、`GET /api/supervisor/cli`、`GET /api/supervisor/handoff`、`GET /api/supervisor/health`、`GET /api/supervisor/inbox`、`GET /api/supervisor/maintenance/safety`、`GET /api/supervisor/persona`、`GET /api/supervisor/responder`、`GET /api/supervisor/responder/persona`、`GET /api/supervisor/state`、`POST /api/supervisor/approvals`、`POST /api/supervisor/approvals/{id}/decide`、`POST /api/supervisor/assignments`、`POST /api/supervisor/assignments/{id}/review`、`POST /api/supervisor/cli`、`POST /api/supervisor/fallback`、`POST /api/supervisor/inbox/{id}/ack`、`POST /api/supervisor/leases/{resource}/acquire`、`POST /api/supervisor/leases/{resource}/release`、`POST /api/supervisor/leases/{resource}/renew`、`POST /api/supervisor/ops-alerts`、`POST /api/supervisor/persona/adopt-embedded`、`POST /api/supervisor/responder/setup`、`POST /api/supervisor/responder/start`、`POST /api/supervisor/responder/stop`、`POST /api/supervisor/setup`、`POST /api/supervisor/start`、`POST /api/supervisor/stop`、`PUT /api/supervisor/handoff`、`PUT /api/supervisor/persona`、`PUT /api/supervisor/responder/persona` | 待查 | 未查 |
| `ws` | `GET /ws` | 否 | 未查 |

上表「需要 emitter」與「Rust 最低版本」只標到「否」或「待查」、「未查」：本次補群組與路由清單時沒有逐條確認，待補。

接線由 `cmd/agents-managerd-go/cmds_<套件>.go` 匯入套件完成。`p2_routes_<領域>_test.go` 的表（`p2_wiring_test.go` 合併成 `p2Groups`，同一群組可分散在多個領域檔）是群組與路由的清單：新增寫入路由沒列進去、群組名不一致、群組沒開卻被 Go 接走，測試都會失敗。同一條路由登記兩次在啟動時 panic。受群組控制的讀取路由用 `deps.RouteGroup(pattern, group, access, handler)` 登記，群組沒開時在認證之前就轉 Rust；測試掃不出漏列的 `GET`，新增時要手動加進表。

P2 之前接手的唯讀路由不受這個開關控制，關掉群組不會讓它們失效。

### 開啟

設 `AM_GO_P2_GROUPS=<群組,…>` 後以 `--live` 啟動 Go 行程。未開的群組路由回 404。

### 回滾

把群組從 `AM_GO_P2_GROUPS` 拿掉（或整個 unset），重啟 Go 行程，該群組的路由就回 404。沒有退回 Rust 的路徑；前門模式已移除。

### 合約測試（歷史，需要 Rust 對照行程）

以下比對對象是 Rust 對照行程。Rust 退場後已不能執行，保留作紀錄。

`godaemon/contract/run-p2-contract.sh`（Linux；不在 `check.sh` 裡，改 P2 路由或 Rust 對應端點後手動跑）起兩個相同的隔離 Rust 測試 daemon，一個直打、一個前面擋 Go，分別在群組全開與全關下比：

- scope matrix 每條路由以 bot、child、無憑證送出，使用者送全部 `GET` 與 P2 寫入，比狀態碼與 `error`／`reason`。使用者對非 P2 路由的寫入不送（會在測試機上做真的事）。唯一允許的差異是 `/internal/*`：Go 固定 404 不轉發。
- 每個群組的寫入序列比狀態碼、回應、WS 事件與全部資料表；全開時請求不得轉到 Rust，全關時必須全部轉到 Rust。

新增 P2 路由要同時加進 `p2_matrix_linux_test.go` 的 `p2Routes` 與 `p2_writes_linux_test.go` 的 `writeSteps`。

P3 全表矩陣用同一支腳本跑：`RUN=TestP3 godaemon/contract/run-p2-contract.sh`（P2 群組加 `rewind`、`schedules` 全開）：

- 每條路由以 bot、child、無憑證送出，使用者送全部 `GET`、Go 已註冊的寫入，以及 Rust 沒有、但 Go 登記了同一路徑的方法（由共用 405 層回應）；比狀態碼與完整錯誤 body（遮掉兩顆 Rust 各自的 bot id、token、資料目錄）。差異依「Go 自己回」或「轉發＋單號」分組列出。
- Go 沒登記、Rust 有的路由列在 `contract/fixtures/p3_pending/<領域>.tsv`（領域 `sup`／`proj`／`bots`／`life`／`host`／`misc`；第一行固定是表頭；方法、路徑、單號、備註），必須被轉到 Rust。目前只剩 `misc.tsv` 的三列例外（`GET /`、`POST /internal/emit`、`GET /ws`）。讀取端讀整個目錄，同一條路由出現兩次（同檔或跨檔）、缺表頭、或舊的單一檔 `p3_pending.tsv` 又出現都算錯。單號欄只收 `P3-xx #n`、`unassigned`（備註寫邏輯在哪）、`go-404`（`/internal/*`）、`go-webui`（`GET /` 由 Go 送嵌入前端）。Rust 沒有某方法、而 Go 登記了同一路徑時由共用 405 層回應，不列進清單（`rust-405` 已廢止）；`/api` 兩邊都是 404，也不列。Rust 的方法集由 `contract/rust_methods_test.go` 讀 `contract/testdata/rust_routes.txt` fixture 取得（自 `daemon/src/api.rs` 抽出固化）。`TestP3PendingListCoversEveryUnportedRoute` 不需二進位，在 `check.sh` 就會擋：Go 新接一條路由要從清單刪掉，Rust 新增路由要補進清單。
- 矩陣裡的 Go 路由來自 `contract/p3_routes_test.go` 的 blank import，必須與 `cmd/agents-managerd-go` 一致（測試會比對）。
- `/ws` 與 `shells/{pane_id}/stream`：14 種路徑別名 × 13 種憑證組合（含 Origin），比握手狀態碼，只有使用者本人能 101。
- 分享入口 SSE（`/s/{token}/api/events`）在 Rust 是獨立 listener，契約目標不提供；Go 接上 `/s/` 路由前，`TestP3SharePortalSSEIsStillPending` 會擋，要先把它加進矩陣（P3-5e）。
- harness 送出的請求都帶 `Idempotency-Key` 並可重放：Rust 對沒讀完 body 的請求回應後會關連線，連線池重用到剛被關的連線時 Go 才會重送，不會隨機 EOF。

### 回應比對工具（cutover-diff，歷史）

比對對象同樣是 Rust，只作紀錄。

`godaemon/cmd/cutover-diff` 對切換方案 1A＋1B＋1C 的 25 條唯讀 GET，依「Rust → Go → Rust」各打一次並比對。只送 `GET`、只連 loopback、不跟隨 redirect、不用環境變數的 proxy。

```sh
cd godaemon && go build -o /tmp/cutover-diff ./cmd/cutover-diff
/tmp/cutover-diff --rust http://127.0.0.1:<Rust port> --go http://127.0.0.1:<Go port> \
  --data-dir <資料目錄> [--routes 1A,/api/drafts] [--samples 5] [--json-out report.json]
```

- 憑證從 `--data-dir` 的 `ui-token` 讀。報告只寫路由、次數、欄位路徑、型別與長度；id 用 `bot#1` 這類代號，`fields.go` 沒列的欄位名寫成 `<key#1>`（路由多了新欄位要補進去）。
- 樣本的 id 只從 Rust 取（`/api/state`、`evidence` 與清單路由）。對話只取已有訊息的 bot：Rust 讀到沒有對話的 bot 時會替它建一列，工具避開這種。
- 結束碼：`0` 全部通過，`1` 有任何一項不通過，`2` 參數或檔案有問題。`--max-duration`（預設 15 分）用完時，沒跑完的路由標 `incomplete`，不算通過。

| 欄位 | 意思 | 通過 |
|---|---|---|
| `same`／`semantic_same` | 逐位元組相同／只有空白、鍵序、跳脫或數字寫法不同 | 是 |
| `diff` | 兩次 Rust 相同而 Go 不同（狀態碼、`Content-Type`、本文） | 否 |
| `unstable` | 兩次 Rust 自己不同，重試 3 次仍在變 | 否 |
| `not_served_by_go` | Go 那份沒有 `X-AM-Served-By: go` | 否 |
| `forwarded` | Go 的 handler 本來就把這種請求轉 Rust（例如 1B 的 supervisor 路由沒有憑證或憑證錯誤），只確認回應相同 | 不計 |
| `errors` | 連線失敗、逾時、Rust 回 5xx、憑證被拒 | 否 |
| `no_sample` | 沒有任何一個真實樣本得到 200 | 否 |
| `no_go_sample` | 有真實樣本得到 200，但沒有一個是 Go 自己回的（例如全部 `forwarded`）；`go_samples` 是 Go 自己回的樣本數 | 否 |
| `empty_data` | 有樣本，但清單都是空的；只提醒 | 是 |

原本的隔離環境腳本 `run-isolated.sh`（起測試用 Rust 與 Go、灌 `isolated-seed.sql`）靠 Go 的前門模式，已和前門模式一起移除。

### 切換入口（已移除）

前門切換（`scripts/ops/go-front/`）只服務已移除的 Rust 前門模式。目錄裡的腳本與 `com.agm.go-front.service` 仍引用 `--upstream`、`--web upstream` 與 `AM_GO_READ_ROUTES`，執行檔已不接受這些旗標，已刪除，不要安裝或執行；`post-swap-check.sh` 是通用的換版後檢查，不屬切換工具，保留。

## 接手的共通規則（live 模式）

- 沒有 Rust 行程可轉發。已登記的路由若仍走到 `Upstream`（handler 裡留下的 `deps.Proxy` 分支、沒接線的依賴），回 502 `{"error":"not_handled_in_go","method":…,"path":…}`，並記一行 warning（方法＋路徑，不含查詢字串；同一條每分鐘最多一行，附上被略過的次數）。完全沒登記的 `/api/*` 路由仍回 404 `{"error":"not_found","what":"route"}`。
- 寫入路由用 `deps.RouteWrite(method, pattern, group, access, handler)` 登記；群組未開或非使用者請求由認證層或 404 擋下，不進 handler。
- `X-AM-Served-By: go` 仍由 Go 自己回的回應帶上。轉發給 Rust 的分支已不存在。
- 啟動時的「維持轉 Rust」只剩非 live 模式：live 模式下 schedules、github、承諾帳本的 deploy_state、projgit、peers 任一缺接線（依賴是 nil 或 PortMode 不是 live）就讓 daemon 拒絕啟動，錯誤訊息寫出群組與原因。
- handler 裡讀 DB／設定失敗、開不起共享寫入池時用 `deps.Fail`：live 回 Rust 的 `LcError::Upstream` 形狀 502 `{"error":"upstream","message":…}`；依賴沒接（runtime 是 nil、`CanEmit()` 為假、`ErrNotWired`、host-login 缺欄位）用 `deps.NotWired`：live 回 503 `{"error":"unavailable","reason":"live_not_wired"}`。非 live 兩者都照舊交給 `Upstream`。

### 資料庫守門（`db.Watched`、`deps.Gate`，待核對）

以下是前門時期的描述，其中「轉 Rust」的部分已不適用；換檔後重開連線池的機制仍在（`internal/db/watched.go`），細節待逐條核對。

Go 要服務的每個請求，以及 `--web embedded` 的首頁與靜態檔，都先確認兩件事，任一不符就把請求轉 Rust，不回錯；`/healthz` 不查：

1. `PRAGMA user_version` 等於 `schemaguard.PinnedVersion`（較舊、較新都算不符）。
2. 資料目錄裡的資料庫檔和目前開著的是同一個檔（`os.SameFile`）。換版失敗回滾（`daemon-swap.sh`）以 rename 換掉資料庫檔時，開著的連線讀到的仍是舊檔。

- 不符之後由背景重新開檔（同時只有一個，失敗隔 1 秒、由下一個請求觸發），重跑 `schemaguard.Check`，通過才換上新的連線池；重開期間的請求都轉 Rust。
- 換池時共用寫池（`db.SharedRW`）一起換掉。舊的讀池與寫池留到換池前就在跑的請求全部離開才關。
- 啟動時 schema 不符、檔案不存在或打不開，行程照樣起來，全部轉 Rust，符合後自動恢復。`ui-token`、`config.toml` 讀不到仍然拒絕啟動。
- 狀態改變時各記一行 log，原因不變就不重複記。
- 寫入路由在探 Rust 之後、進 handler 之前再確認一次：等探測結果的期間資料庫檔可能已被換掉。
- 確認之後、handler 用資料庫之前的窗口沒有處理：Rust 在這之間停掉、換檔的話，該請求可能讀到或寫進舊檔。Rust migrate 最後才蓋 `user_version`，所以升版中途 Go 也可能短暫讀到新舊混合的 schema。
- `--shadow-db` 不經這道守門。

## 各群組的行為

以下各段的「轉 Rust」條件是 Go 接手前的歷史描述。live 模式的實際結果是 404，或 handler 自己回的 503 `not_wired`。逐段改寫仍待辦。

以下只列共通規則之外的部分。

### lineage

八條路由（六條寫入，加上 `GET …/lineage`、`…/lineage/stats`）都收使用者與 bot（`UserAndBot`，憑證錯誤與 service 由 Go 的認證層直接回）。同專案的 bot 能讀；寫入限使用者、母子模式的頂層 bot、expert 的 `manager`、AGM 角色（巡檢／協調者）與代班中的副管理者（`advisor`／`specialist`），其餘回 403 `role_required`。`claim` 的 `holder_bot_id` 是呼叫的 bot（使用者為 `null`）。兩條 `GET` 不分組，使用者一律由 Go 回；bot 的讀取要 `lineage` 群組開著才由 Go 回，沒開就轉 Rust。

兩條 `GET` 的專案 id 不是 UTF-8 時由 Go 回 400。`create`／`advance` 會在 session 屬於某顆本機 bot、其身份不在 `config.toml`，而 Go 的工具偵測快取沒有注入或還沒偵測過本機時轉 Rust。`wire_projects_routes.go` 以 `ConfigureTools(c.hosts.tools)` 注入快取。

回寫 rollout token 時，記憶體讀數記到 `c.lcTurn.ledger.PromptCache()`（`SetSessionTotals`）；Go 的 codex prompt cache 巡檢還沒有人呼叫，所以裡面目前沒有 run 可更新。Rust 的記憶體讀數（`prompt_cache::record_session_total`）不受影響，由 Rust 的週期讀取補上。

### drafts

bot／專案／shell pane 刪除時清草稿仍由 Rust 做。

### readmarks

Go 寫 `bot_reads`。commit 後依序送 `bot_read_seen`（Rust 的 Web Push 已讀處理，標記沒前進也送）與 `bot_read`（只在標記前進時）。`at` 用 `rstime.ParseRFC3339`（同 chrono），解不開回 400 `at must be an RFC 3339 timestamp`。

### ledger

資料層在 `internal/ledger`。三條路由都收使用者與 bot（`UserAndBot`，憑證錯誤與 service 由 Go 的認證層直接回）：同專案的 bot 能讀；寫入限使用者與專案管理入口（expert 的頂層 manager、副管理者、`parent_child` 的頂層 bot），其餘回 403 `role_required`。child 只能讀同專案。承辦人必須是專案管理入口的檢查在寫入交易內做。寫入後逐項推 `ledger_updated`。

另外轉 Rust：

- `ConfigureDeploy` 沒設時，回應可能需要 `deploy_state`（列出的項目裡有 `answered` 且帶 `deploy_sha` 或交付文字含 sha 的；`PATCH` 的結果會成為這種項目）；`PATCH` 在交易內放棄、什麼都不寫再轉。

`deploy_state` 由 `internal/ledger/deploy.go` 照 `ledger_deploy.rs` 算：從 `Exe` 往上找 repo（找不到用 `~/project/agents-manager`），專案不是這個 repo 就不帶欄位；是的話經 `HostExecPort` 在本機跑 git（上限 20 秒），sha 都是線上 sha 的祖先回 `live`，否則 `pending`。線上 sha 不明（`unknown`）或 git 失敗時不帶 `deploy_state`，與 Rust 相同；拿不到本機 fence 當成 git 失敗。

接線在 `cmd/agents-managerd-go/wire_projects.go`（`wireProjects`，缺項登記在 `projectsGaps`）。正式環境仍由 Rust 寫同兩張表，切換時同一件事只能有一邊跑；Go 的寫入交易是 `BEGIN IMMEDIATE`，更新帶 `version` 條件：

- 收件：`ingest.Service.IngestUserPrompt` 已填進 `sendwire.Ext.IngestUserPrompt`，`[ledger] auto_ingest` 每次從 `c.hosts.cfg` 的記憶體值讀（同 Rust `cfg().get()`，手改檔案不熱載入）。啟動路徑（`start.Sends`）走 `c.projects.ingest.IngestStartPrompt`，daemon 自己排的回合由 `start.Relay.Daemon` 分辨。
- 代班改派與摘要：`ledger.DeputyLedger` 已在 `wireAPIRelay` 填進 `relay.Deps.Ledger`。
- 提醒：`c.projects.sweepReminders` 由 `c.lcRun.peers.SweepChildDone` 的最後一段呼叫（見「relay 週期清掃」）。`crid` 的雜湊與 Rust `DefaultHasher` 同值，切換前後仍會去重。
- 啟動摘要：`ledger.StartupDigestFor` 已指派給 `c.lcRun.launcher.StartupDigest`。
- `ConfigureDeploy` 只在 `c.rt.Mode == ports.ModeLive` 且 `HostExec` 也是 live 時由 `wireLedgerDeploy` 呼叫（`LiveSHA` 是 `buildSHAFull`，關機時 `ResetDeploy`）；影子模式不設，因為 Go 的 sha 與執行檔路徑不是線上 daemon 的。`buildSHAFull` 讀執行檔的 `vcs.revision`，建置時沒有 `.git` 就是 `unknown`。

### outbox

Go 只處理本機專案的 bot。遠端主機、分享 bot 與有 agy 圖片的清單、agy 圖片路徑，以及任何 Go 讀不到或不確定的情形都轉 Rust。

### misc

`fs/dirs` 只處理本機；遠端主機、axum 可能解讀不同的 query 與 body 轉 Rust。OS 錯誤訊息由 `internal/rustio` 照 Rust `std::io::Error` 的顯示格式組出。

### github

本體在 `internal/github`（origin 偵測、120 秒快取、issues、submodules），路由在 `internal/api/github`。權限由 `internal/auth` 的 middleware 判：`refresh` 給使用者與 AGM 角色，三條 `GET` 給使用者與同專案的 bot。指令一律經 `HostExecPort`：`git` 15 秒、`gh` 40 秒，stdout 上限 64 MiB（Rust 沒有上限）。

轉 Rust 的情形：沒有 `Configure` 或依賴不齊；`refresh` 的 `Deps.Events` 是 nil；專案 id 不是 UTF-8；`{number}` 不是 u64；query 的已知欄位重複、不是 UTF-8、`limit` 不是 u32，或 `url.ParseQuery` 不收。

接線在 `wire_projects.go` 的 `wireProjectGitHub`，整個 core 只有一顆 `Detector`、`Cache` 與 `Registry`；`HostExec` 的模式與 `RuntimeSet` 不一致或依賴不齊時不 `Configure`，群組轉 Rust：

- 同一顆給 `api/github.Configure`、`projecthooks.Hooks.GitHub`、`c.api.state.GitHub`（`/api/state` 的 `github`）。`Deps.Events` 是 `c.bus`，不能換成 `deps.Emitter`：Rust `/internal/emit` 的白名單沒有 `project_changed`。
- 開機掃本機是復原步驟 185 `github detect_all`（排在 supervisor 之前），背景執行。主機移除或同名改設定時由 `hostEvents.ForgetHostObservations` 清快取。
- 主機對帳後的掃描還沒接：`reconcile.HostPass` 沒有人建，它的 `Survey.SpawnDetectGithubHost` 要給 `c.projects.scan`。
- 影子模式的 `HostExec` 一律拒絕：偵測結果是 `null`、submodules／issues 回錯誤，影子比對要排除。
- 偵測快取在 Go 行程內，Rust 的 `/api/state` 看不到；`github` 群組要跟由 Go 服務的 `/api/state` 一起開，否則 `refresh` 的結果不會出現在網頁的專案清單。

### peers

`internal/api/peers` 對照 Rust `expert_peers::list`：不帶 `for` 回同事與群集，帶 `for` 回派工候選與 `fork_suggestion`。使用者與同專案的 bot、child 可讀。每顆有 run 的 bot 問一次 herdr `agent.get`，上限 2 秒，問不到、pane 不符或 fence 已換代時，同事列表記 `unknown`，候選用 `runs.agent_status`。

轉 Rust 的情形：沒有 `Configure` 或依賴不齊；專案 id 不是 UTF-8；`for` 重複、不是 UTF-8，或 `url.ParseQuery` 不收這個 query。

接線在 `wire_projects_routes.go`（domain `projects_api`，排在 `api` 之後）：`Clusters`、`Deputy` 是 `wireAPIRelay` 組好的那一份，`Agents`＝`c.rt.HerdrPort`，`Hosts`＝`c.hosts.auth`，`Quotas`＝`c.run.quotaStore`。quota.Store 或它的身份來源沒接、`c.lcObs.peers.quotas` 與 `c.run.quotaStore` 不是同一顆、或 `HerdrPort` 的模式不一致時不 `Configure`；目前 quota.Store 還沒有人建，所以一律轉 Rust。
### misc-reads

`internal/api/miscreads`（`GET /api/quota` 在 `internal/api/quotaapi`，見下一節），全部唯讀。接線在 `cmd/agents-managerd-go/wire_miscstate.go`（domain `misc_state`，排在 `misc_writes` 之後），讀的是 core 組好的服務，不讀 Rust 的記憶體。

| 路由 | `Configure` 之後 | `Configure` 之前 |
|---|---|---|
| `models` | 全部由 Go 回：固定清單、`self_host`、停用的 409、清單快取與重抓（`c.run.models`） | 只回 `claude-api`／`openai-api` 固定清單與本機 kind 停用的 409，其餘轉 Rust |
| `mem` | `c.misc.mem.Sample`，含遠端 | 轉 Rust |
| `mem/processes` | `c.misc.mem.Processes`，不認得的主機 404、取樣失敗 502 | 只回本機即時取樣，其餘轉 Rust |
| `judge/settings`、`judge/shadow` | `c.hosts.cfg` 的 `[judge]`（與 `PUT` 同一份）；`shadow` 的列查 DB | 轉 Rust |
| `push/vapid-key` | `vapid.json` 已有的公鑰；檔案不存在或 Rust 會重產的內容轉 Rust（Go 不寫檔） | 同左 |
| `push/subscriptions`、`push/settings` | 資料目錄的 JSON 檔 | 同左 |

- query 有重複欄位、解不開的 `%`、非 UTF-8，`judge/shadow` 的 `limit` 不是整數，或 `models` 沒帶 `kind` 時轉 Rust。
- `models`：沒有 AGM 角色的 bot 只讀 10 分鐘內的快取，沒命中回 503 `model_cache_miss`（`Retry-After: 30`）並由 `c.run.modelsRefresh` 排背景刷新；`refresh=1` 由認證層限使用者與 AGM。
- bot 讀 `judge/*` 轉 Rust 判斷；帶 child 憑證的請求照共通規則轉 Rust。
- shadow 下 CLI、遠端與金鑰檔都被拒：`models` 回上次存檔的清單或 502，`mem` 每台主機帶 `error`，`judge/settings` 的 `key_present` 是 false。

### quota

`internal/api/quotaapi`，沒有 `Configure` 時整條轉 Rust。`GET /api/quota` 屬 `misc-reads`，四條寫入屬 `quota`。快照、停工 bot 與暫停都讀 core 的那一份（`c.run.quotaStore`、`heldBotsSnapshot`、`resetsnooze.Store`），這裡不另建 store。

- `GET /api/quota?refresh=1`：各主機平行、每台五種 kind 平行重抓，最多等 20 秒；逾時照樣回當下的快照並帶 `x-am-quota-refresh: pending`，重抓在背景跑完。
- `POST /api/quota/probe`：`ClaudeDeps.ForceProbe`；bot 轉 Rust 判斷。
- `POST /api/quota/reset-credit/use`：付費動作，只限使用者。讀數裡沒有可用的券、或指定的 `credit_id` 不在可用清單時，呼叫 app-server 之前就回 409／404；每次請求一把新的 128 位冪等鍵，只呼叫一次、失敗不重試。呼叫端斷線不會中斷兌換後的重抓與續作。只有 `reset` 才對同主機、同額度 key 的停工 codex bot 各送一則續作提示。
- live 的重抓、探測與用券用 `c.run.pollers`（codex、claude、grok）、`c.run.agy`、`c.hostSvc.muse`，跟背景迴圈是同一份 deps，鎖與退避共用；shadow 一律由 `sealQuotaActions` 拒絕。
- shadow 下不探測 CLI、不連遠端、不用券：重抓只回現有快照；探測回 502，用券在券的檢查之後回 502。

### updates-read

`internal/api/updatesread`，由 `wireUpdatesRead` 組裝。沒有 `Configure`、或下面的條件不成立時整條轉 Rust。

- `GET /api/changelog`（只收 user）：`internal/changelog` 的 `Service.Lookup`，失敗也回 200，原因寫在 `error`。沒給 `to` 要探磁碟版本，所以 `events.in.HostFence`、`events.in.Hosts`（`bindHostInputs` 指派）是 nil 時轉 Rust。每個 kind 快取 600 秒；抓取失敗沿用舊內容，連續超過 3 次或距上次成功超過 6 小時才回錯。agy、grok 與 GitHub Releases 備援只連允許清單、不跟轉址；claude、codex、herdr 跟轉址。
- `GET /api/upstream-updates`（user 與 bot）：讀 `c.hostUp.watch` 的快照，不觸發抓取。`c.events.runtime` 沒建起來（還有待接的 events 輸入）時沒有巡邏在更新快照，轉 Rust。
- 連外走 `c.deny`，shadow 下 changelog 一律回抓取失敗；live 的 HTTP port 由 P4 接。
- `c.updates.changelog` 是唯一一份快取，上游巡邏的 `CodexChangelog` 與這條路由共用；changelog 翻譯（M3b）也用它的 `Fetch`／`TargetSections`／`Lookup`。
- 迴圈 `upstream-refresh` 訂閱 `c.bus`，收到 `kind_prefs_changed` 就跑 `Runner.RefreshNow`。`publishWS()` 之後 `prefs` 群組的 `deps.EmitAfterCommit` 走 `deps.Emitter.Local` 進 `c.bus`，對應 Rust 寫入 kind prefs 後的 `upstream_update::refresh_now`；其他事件不觸發重算（`upstream_refresh_kind_prefs_test.go`）。

### ai-api

服務層在 `internal/services/ai/{claudeapi,apicap,balance,consolebalance,changelogtext,review}`，路由在 `internal/api/aiapi`，由 `wire_translate.go` 的 `wireAIAPI` 組裝。一律用 core 的 `config.Store` 與唯一一顆 `claudeapi.API`（連同它的記憶體帳本）；沒有 `Configure` 就整條轉 Rust。金鑰只回 `key_present`／`key_error`；寫入請求的 body 型別在 log 裡一律遮掉。bot 打 Rust 是 `UserOrAgm` 的路由（`claude-api/settings`、`ledger`、`claude-update/review`）轉 Rust 判斷，其餘由 Go 拒絕。

仍轉 Rust：

- `config.toml` 讀不到或解析失敗、讀 body 中途斷線。
- 分診不在這個行程做（`Service.AnalysisGap()` 有值，見下）：`POST claude-update/review` 的分診分支與 `POST /api/release-triage/auto`、`/verdicts`、`/publish` 整條轉 Rust，在寫帳本之前就判斷。
- 餘額：設定了 console 登入態，而該家用的 port 不是 `ModeLive`（Claude 看 `HostExec`，OpenAI 看 HTTP 與 `LocalFS`，缺一不可）。獨立 shadow（`Deps.Standalone`）沒有 Rust 可轉，才回下面的 `error` 快照。

changelog 內文用 `c.updates.changelog.Lookup`（見 updates-read）。

共用分診（`claude_review/triage.rs` 的 `start`，`internal/api/aiapi/triage.go`）：

- claude／codex／agy／grok 的 `POST claude-update/review` 在 `release_triage` 用途可用、或帳本已有這一版時走這裡；上游巡邏的 `KickDetected`（`auto`）也走這裡。條目用 `releasetriage.BuildEntries` 切，`InsertVersion` 只補帳本沒有的版本，不覆寫既有列。
- 背景只處理 `pending`（分診）、手動時的 `failed`（重試）與 `judged`（只重跑 publish）；`dispatched`、`published`、`empty` 不動。
- 手動、自動與排程（`POST /api/release-triage/auto`）都用 `c.triage.svc` 這一顆 `releasetriage.Service`，同一把 `analysing` 鎖。
- 這把鎖只在一個行程內有效，所以三個入口共用一個條件 `c.triageGap`（`wire_releasetriage.go`）：HTTP 與 `HostExec` 都是 `ModeLive`，而且 `ai-api`、`release-triage` 兩個群組都由 Go 處理，少一項就全部留給 Rust。條件只看設定與 port，兩個群組不會互等。`KickDetected` 沒有請求可轉，不動作、記一行 log。
- 切換限制：`ai-api` 與 `release-triage` 兩個群組要同一批切到 Go；Go 轉 live 前要先停掉 Rust 的上游巡邏，否則同一版可能付費兩次（Rust 巡邏的 `kick_detected` 不經路由群組，`c.triageGap` 擋不到）。只關 `release_triage` 用途不夠：巡邏還會觸發付費的 changelog 翻譯與 herdr 分析，兩邊共用設定檔時也會連 Go 一起關掉。
- `releasetriage.APIModel` 是 `Service.Model` 的正式實作，由 `wireAIAPI` 指派，共用 core 唯一的 `claudeapi.API`。`Enabled` 看 `[claude_api]` 總開關、`release_triage` 用途開關與 key 檔；每小時名額、記帳在 `API.Complete`；輸出上限再以模型上限封頂。
- claude 的 binary diff（`releasetriage.BinaryDiff`）走 `c.rt.HostExec`，逾時 150 秒，任何失敗都當作沒有；不是 `ModeLive` 就不執行。

Console 餘額（`claude_console_balance.rs`、`openai_console_balance.rs`，`internal/services/ai/consolebalance`）：

- `c.ai.console` 一顆，快照在記憶體；兩支 balance GET 的 `console` 讀它。迴圈 `claude-console-balance`、`openai-console-balance` 啟動先讀一次，之後照設定的分鐘數（最少 5），不該跑就清掉快照、300 秒後再看。
- Claude：agent-browser 走 `c.rt.HostExec`，固定 session，總逾時 60 秒；不論成敗、包含關機取消，最後都會 `close`（15 秒）。讀成功才把登入態寫回：同目錄 0600 暫存檔 → 驗證有 cookie → chmod 600 → rename，失敗刪暫存檔。
- OpenAI：直接打官方端點，總逾時 30 秒；access token 剩不到 24 小時才續期，同一把 refresh token 失敗後不再試。逾時或關機中斷不算續期失敗。
- Claude 的 `HostExec`、OpenAI 的 HTTP 或 `LocalFS` port 不是 `ModeLive` 時，該家不起瀏覽器、不讀登入態檔、不打網路，快照是 `error`，不記 WARN；只會 stat 登入態檔在不在。
- 切換限制：Go 轉 live 前要先停掉 Rust 的兩個 Console 餘額迴圈——OpenAI 兩邊會搶同一把 refresh token 續期，Claude 兩邊會互關同名的 agent-browser session。
- 登入態檔的權限與擁有者：Rust 讀檔前不檢查，Go 相同。錯誤只放類別、HTTP 狀態碼，或 agent-browser stderr 第一行的前 160 字。

## P3 接線地基（W0，#2517，`cmd/agents-managerd-go/wire*.go`）

計畫與各單範圍見 `reports/plan-go-p3-wiring.md`。

- 不帶 `--shadow-db`：不建 `core`，行為與之前相同。
- `--port <未使用的埠> --shadow-db <絕對路徑>`：`db.OpenShadowRW` 開隔離寫池、建 `core` 並 `validate()`；不跑啟動復原、不起背景迴圈。
- `--shadow-db … --shadow-run`：另外依 `order` 跑 `c.recover`（失敗記 warn 繼續）並啟動 `c.loops`。`buildCore` 一建好就把 `state.Startup` 設成未就緒（寫入路由回 503），`start` 跑完全部復原步驟、起完迴圈且沒有任何步驟失敗才設 ready；有步驟失敗或復原中途關機就維持未就緒（Rust 是記 warn 後照樣 ready，這裡較嚴，避免 API bot barrier 等依賴「復原期間獨占」的步驟誤判）。單獨帶 `--shadow-run` 會被拒絕。
- `--shadow-run` 的驗收證據：每個復原步驟記一行 `shadow-run 復原步驟 order=… step=… result=ok|failed|skipped_shutdown`，每個迴圈啟動記 `shadow-run 背景迴圈 loop=… restartable=… result=started`，關機 join 後每個迴圈再記 `result=joined|not_joined`；就緒時記 `shadow-run 就緒`。單獨 `--shadow-db` 不印這些。
- P3 只接 `ports.ModeReplay`；`buildCore` 對其他 mode 一律回錯（P4 切換單才放寬）。
- shadow 模式的資料目錄是 shadow DB 所在目錄（`RuntimeMeta.DataDir`／`BotDir`），不是正式資料目錄。`LocalFS` 的寫入類呼叫（Chmod、MkdirAll、Rename、WriteFileAtomic、Remove、OpenAppendPrivate、LockExclusive）只准落在該目錄內；`HostExec`、`ProcEnv` 與給 web push／API HTTP 用的 `c.deny` 一律回 `PortUnavailable` 並計數。
- 影子 `/api`（`shadow_api.go`、`shadow_http.go`）：`--shadow-db` 掛上全部已登記的路由（含 `/hook`、`/relay`、`/ws`），身分驗證與正式相同，全部群組固定開（不看 `AM_GO_P2_GROUPS`），只聽 127.0.0.1。
  - 啟動：`agents-managerd-go --port 17791 --data-dir <正式資料目錄> --shadow-db <暫存目錄下的專用子目錄>/agents-manager.sqlite3`，需要復原與背景迴圈再加 `--shadow-run`。DB 要先 checkpoint；實際讀寫的是專用子目錄內的私有複本，關機就刪，不會寫回你給的那個檔。
  - token：用影子目錄的 `ui-token`（`X-AM-Token` header，`/ws` 用 `?token=`）。沒有就產生一顆（0600），不印進 log；service token 放影子目錄的 `service-tokens/<id>.token`。兩者必須是唯一硬連結的一般檔案，符號連結不收。不要把正式的 `ui-token` 複製進去。bot token 看影子 DB。
  - 上游：沒有。原本會轉 Rust 的請求一律回 503 `{"error":"unavailable","reason":"shadow_no_upstream","method":"GET","route":"/api/models","registered":true}`，不帶 `X-AM-Served-By`；Go 沒登記這個方法與路徑時 `route` 是 `null`、`registered` 是 `false`。內容不含實際路徑、query、body 與憑證。
  - 刻意拒絕：`reason` 是 `shadow_refused`（其餘欄位相同，帶 `X-AM-Served-By: go`）。目前只有 `POST /api/fs/dirs`，它會在影子目錄外建資料夾。依賴沒接上的仍回 `not_wired`，碰主機、herdr、外部 HTTP 的回各路由自己的錯誤。
  - 影子根目錄或 DB（解開符號連結後）等於、包含或位於正式資料目錄（含設定指定的資料目錄）時拒絕啟動；影子根目錄裡有符號連結指到那些地方，或有懸空符號連結，也會拒絕啟動。影子續接會略過對話檔的倒回錨點寫入。
- 開 shadow 寫池（`db.OpenShadowRW`）與 import `internal/shadow` 只准出現在 `cmd/agents-managerd-go/wire_shadow.go`：`internal/db` 的 formal-path 守門只對這個檔的完整路徑放行（raw `sql.Open` 仍不准），cmd 其他檔與正式程式碼照擋；它的入口 `openShadowPool`／`shadowReplayPorts` 只由 `buildCore`／`newRuntimeSet` 呼叫，`buildCore` 只在 `--shadow-db` 分支內呼叫（`wire_shadow_test.go`）。
- 單一實例只在 `wire.go` 的 `buildCore` 建：shadow 寫池、`db.CoreStore`、`eventbus.Bus`、`eventbus.TurnBus`（`c.turns`，`messages.Deps.Turns`、`supapi` 等共用）、`intents.Holds`、`appstate.Daemon()`。`events.Worker` 只准在 `wire_events.go`、`hostauth.Manager` 與 `config` shadow store 只准在 `wire_hosts.go` 各建一次（`TestOnlyWirePortsBuildsSideEffectingPorts`）。
- 各領域檔（lifecycle 分 run／observe／poll／turn／send 五個：`c.lcRun`、`c.lcObs`、`c.lcPoll`、`c.lcTurn`、`c.lcSend`）提供 `wire<領域>(c *core) error`，只建構：服務指標放進自己的 `<領域>Wiring`、背景迴圈 append 到 `c.loops`（名稱必須在 `knownLoops`）、復原步驟 append 到 `c.recover`、關機收尾用 `c.onShutdown`（反序執行，早於關 DB）。
- 登記表按 #2564 的領域拆在 `wire_dom_{sup,proj,bots,life,host,misc}.go`：每檔有該領域的 `<領域>Domain`（內嵌進 `core` 的 `<領域>Wiring` 欄位）、`wirings()`、`<領域>AllowedNil`、`<領域>PendingPorts`、`<領域>Loops`，合併成 `allowedNil`／`pendingPorts`／`knownLoops`（兩個領域登記同一個鍵在啟動時 panic）。接線或清單增減只改自己領域的檔；`wire.go` 的 `domains` 是跨領域的建構順序，留在原處。
- `c.lifetime()` 是 daemon 生命週期 ctx（關機時才取消，無 deadline）：會延續到請求或訂閱結束之後的工作（status line、pane 關閉重試、`Runtime.Background`、`Host.Dispatch`）一律用它，不用請求 ctx。
- 另有 `c.schedules`（W9，`wire_schedules.go`：`schedules.Host` 正式實作與 schedules poller）。
- `validate()`：`<領域>Wiring` 的每個欄位不得為 nil；服務裡型別名以 `Deps` 結尾或欄位名為 `deps` 的 struct，其介面／函式／指標／map／chan 欄位不得為 nil 或 typed-nil；刻意為 nil 的路徑登記在 `allowedNil` 並寫理由。`ports.RuntimeSet` 尚未接上的欄位登記在 `pendingPorts`（值是負責的單），接上的人同時把該列刪掉；表清空後 `validate()` 才會呼叫 `RuntimeSet.Validate()`。
- 關機順序（對照 Rust `finish_serve`）：取消生命週期 ctx → HTTP `Shutdown` 最多 20 秒，逾時 `Close` → 等背景工作最多 30 秒，逾時記下名稱後放棄 → `onShutdown` → 關 shadow 寫池。


## P3 supervisor 接線（W3，#2522，`internal/supervisor/supwire`、`cmd/agents-managerd-go/wire_supervisor.go`）

- `supwire.Build(Config)` 組出 `Wiring`：`supapi.Runtime`（`APIRuntime()`）、`RuntimeSet` 的十個 supervisor ports（`AssignPorts`）、兩條背景迴圈（`supervisor-health` 可重啟、`supervisor-runtime`）、兩個復原步驟（190 `supervisor cli refresh`、200 `maintenance release restart lease`）。190 用 `herdrshim.AgmShim()`（與 Rust `AGM_CLI` 同一份 `scripts/agm.py`，`Config.EmbeddedCLI` 必填）刷新已設定角色的 `bin/agm`，跟 Rust `refresh_on_startup` 一樣永不讓啟動失敗：寫不進去記 `agm_cli_stale` inbox；角色 `cwd` 為空時用 `<data dir>/supervisor/AGM`、`…/AGM-responder`。shadow 模式寫 shadow 目錄外的角色目錄會被 `shadowFS` 擋下（結果 `failed`），內容相同時不寫。`wireSupervisor` 只建構並呼叫 `supapi.Configure`；關機時 `supapi.Reset`，路由交還 Rust。
- 上游服務（prompt orchestrator、queue、start／stop、messages、quota、judge、process dump）以 `supwire.Sources` 的延遲 provider 取得；provider 是 nil 時 adapter 回 `ErrUnwired`（HTTP 邊界是 `LcUnavailable`），不回成功。`RunPaneReader`、`HostRuntime` 用 `LazyPanes`／`LazyHostRuntime` 在呼叫當下讀 `c.rt`，未接上回 `PortUnavailable`。
- controller loop 只有一條：`supapi.Loop`（依 generation 啟動、由 `appstate.Background` join）；`controller.Runtime` 只提供 `TickOnce` 與 `BackfillQuotaLimitsOnce`。`supervisor::lock` 的單一實例是 `controller.OpLock`，API 透過 `supwire.OpLocker` 共用同一把。
- idle_sleep 四個接點由 `Wiring` 提供：`IdleSleepWakeLocked`（prompt，呼叫端已持 bot 鎖）、`IdleSleepWake`（restart／啟動，清睡眠標記）、`ObserveStatus`（events）、`RetainRuns`（s6）。intent 失敗寫入 supervisor inbox 用 `Wiring.FailureInbox()`。
- service principal：`deps.UserBotAndService` 只用在 Rust `service_auth::allows` 表內的 supervisor 路由（`GET /api/supervisor`、`/health`、`/state`、`/maintenance/safety`、`POST /leases/{resource}/renew|release`）；表外路由仍由 `auth` 的 service scope 擋下（403 `service scope denied`），`ops-alerts` 不在表內。
- `roles::coalesce_patrol` 已移植為 `store.CoalescePatrol`（#2544）：未送出的 `health_changed` 只留寫入順序最新一筆（`created_at DESC, rowid DESC`），送出前開又恢復的 incident 兩筆一起結案；被合併列 `state='handled'`、`acked_by='daemon'`、`merged_into` 指向留下那筆，合併數累加到巡檢角色的 `merged`。
- 尚未移植的部分：`HostProbes.PrimaryKeepWarmTick`（回 `ErrNotPorted`，tick 段刻意不跑，見下）。`maint` 的升級判定只讀 `DeployBehindInfo.CodeCommits`（#2480），結果快取 60 秒，讀取失敗當 0、不升級。`[supervisor]` 的協調者通知兩欄（`responder_batch_secs`、`responder_max_backoff_secs`）在呼叫時讀 `c.hosts.cfg`；巡檢通知與健康門檻還用與 Rust 相同的預設值，改讀設定檔的接線在 `go/2534-supcfg`。
- 巡檢核心（`internal/supervisor/patrol`，對照 `am-supervisor/src/supervisor/mod.rs`、`build_info.rs`）：`Service` 提供 `StartRequested`／`StopRequested`／`StartManager`（呼叫端已持 op lock，先寫 `desired_running` 再動作）、`Assign`（自己拿 op lock，先提交再以同一個 `client_request_id` 送）、`CheckAssignable`、`StatusJSON`、`SanitizedState`。`Deploy` 是 `last-deploy.json` 的讀寫，部署時間在步驟 190 開頭標記；建置 sha 取自 Go 的 vcs 資訊，沒有時是 `unknown`、不寫檔。
- `/api/supervisor/health` 與 health loop 共用 `Wiring.healthSnapshot`：還沒有來源的欄位（`quota`、`due_actions`、`release_triage`）放 `{"error":"unavailable","reason":"not_wired|not_ported","what":…}`，不放 null 冒充正常。`Sources.DeployBehind`／`DeployUserEscalated` 在呼叫時讀 `c.deploy`（S2）；`ReleaseTriageHealthProbe` 在呼叫時讀 `c.triage.svc.HealthProbe`，`DueActionsSnapshot` 是 `dueactions.Snapshot`。
- tick 的 `primary_keep_warm` 段不做事：sweep 只由 `keep-warm` 迴圈驅動（見 lifecycle_turn 段）。
- responder（P3-3e，`internal/supervisor/responder`）的 `Notify`／`WatchdogTick` 由 tick 的 `responder_notify`／`responder_watchdog` 段呼叫，兩段外層都不持 supervisor 鎖（同 `runtime.rs`），看門狗啟動時自己拿。`Wiring.ResponderDeps()` 每次重組：quota（`BotQuota`＋`QuotaStore`，含 `NoFiveHour`）、prompter、login probe 在當下取，缺一個就整段以 warn 具名略過、不寫 DB，補齊後下一輪自動開始跑；看門狗的 `DeadlineCache` 全 `Wiring` 共用一個。
- provider 現況（`wire_supervisor_sources.go`、`wire_supervisor_judge.go`，一律在呼叫時讀 core）：
  - 已接：`Judge`（與 `c.pending.judge` 同一顆，`Sweeper`／`CollisionSpawner` 各一個；影子模式不讀金鑰）、`Login`（`tuiprompts.ShowsLoginProblem` 經 `c.rt.RunPaneReader`）、`Processes`（`memproc.LivePaneProbe.Dump` 走 `c.rt.HostExec`，影子模式由 `c.deny` 拒絕）、`RecordModel`（`c.hosts.project.UpdateAndProject`）、`ApplyLive`（`Slash.ApplyLiveSetting`）、`ReleaseTriageHealthProbe`、`DueActionsSnapshot`。
  - 已寫好、等上游實例：`BotQuota`、`Identities`、`QuotaStore`、`QuotaSnapshot` 等 misc（#2564 M10）建 `c.run.quotaStore` 與 `c.run.peers.quotaIDs`；在那之前撞限查不到就是未接線，assign 停在 `queued`、協調者兩段略過。`Messages` 等 life 指派 `c.lcSend.peers.Messages`；在那之前睡眠通知與 judge 回報給 parent 的系統訊息寫不進去（記 warn）。
- 巡檢 setup（`internal/supervisor/patrolsetup`，對照 `setup.rs`）：`EnsureEnv`、`EffectivePersona`、`DeployFiles`、`WriteRuntimeJSON`、`ProjectPersona`、`StripRemoteControlArgs`；角色 bot 與檔案部署共用 `responder.EnsureRoleBotIn`／`DeployFiles`，identity fence 持到 config 寫完。協調者人設寫回是 `responder.SetPersona`／`ApplyPersona`。`supwire.Config.Setup`（`SetupPorts`）由 `wire_supervisor_setup.go` 提供：config 走 `c.hosts.project`，`Shell` 接 tools 快取（#2483，只存在於 shell 偵測的身份也算已設定），啟停與送出在呼叫時才讀 `c.lcRun`／`c.lcSend`。復原步驟 `supervisor strip remote control args` 與 CLI 刷新同為 190、登記在它前面（`serve.rs` 的順序），失敗只記 warn。
- supervisor 啟動步驟（`wire_supervisor_boot.go`）：1 `retire legacy sleep markers`（`idlesleep.RetireLegacySleepMarkers`，對照 `startup.rs`，失敗讓啟動失敗）、189 `supervisor responder merge into manager project`（`responder.MergeIntoManagerProject`，在 190 的 `supervisor strip remote control args` 前面，失敗只記 warn）。
- `internal/dueactions`（`due_actions.rs`）：`Snapshot(ctx, store)` 讀不到 DB 時記 warn 並回 `null`，store 沒給回 `ErrUnwired`。全鍵 quota 快照是 `runwire.QuotaSnapshots`／`QuotaSnapshotSource`：孤兒主機的鍵丟掉、沒有讀數的基本 kind 不列，過期的鍵另外回一份（`ports.QuotaSnapshot` 沒有 `stale` 欄位）。兩者由 `supwire.Sources` 的 `DueActionsSnapshot`／`QuotaSnapshot` 接進 supervisor。
- 內嵌人設：`internal/supervisor/personadoc/assets/*.md` 是 `docs/goals/agm-{supervisor,responder}-persona.md` 的副本，改 docs 那份要一起複製過來，`TestEmbeddedPersonasMatchDocsGoals` 比對（`scripts/ci-rules.tsv` 已對到 go）。
- 路由（`supapi/responder_routes.go`、`cli_routes.go`，群組 `supervisor`）：`GET /api/supervisor/responder`、`POST …/responder/{setup,start,stop}`、`GET`／`PUT …/responder/persona`、`GET`／`POST /api/supervisor/cli`。setup／start／stop／改人設全程持 `controller.OpLock`，setup 不啟動 bot；人設先存 DB、留痕，再投影，投影失敗回 409 `persona_sync_incomplete`。
- 部署與換版窗口（S2，`internal/deploynow`、`internal/deploywait`、`internal/api/deploy`、`wire_deploy.go`，群組 `deploy` 預設關）：`GET /api/deploy/status`、`POST /api/deploy/now`、`POST /api/deploy/wait/{escalate,dismiss}`、`POST /api/services/daemon-swap/{probe/{id},restart-window}`。排程器 kick、`git fetch`、寫／刪部署請求檔都經 `deploynow.Actions`；shadow 一律回 `PortUnavailable`，正式實作 `deploynow.LiveActions` 還沒有人接。唯讀 git（`rev-parse`／`rev-list`／`diff`／`log`／`merge-base`）照跑，對象是 `deploynow.RepoDir` 找到的 repo。probe 在 `lcSend` 的相依沒接齊前轉 Rust；body 無法逐字重現 axum 拒絕（含未知欄位）時也轉 Rust。線上 sha 取 Go 的 `vcs.revision`（短碼 9 碼），拿不到是 `unknown`。restart-window、status 與 `supapi` 的 acquire／safety 共用 `c.sup.w.Maint`（`DeployBehind`、`DeployUserEscalated` 同一份來源），`/api/state` 的 `deploy_wait` 用 `c.deploy.wait.View()`。
- 事故探針來源：`HealthLoop.Hosts`／`Guards`（`supwire.Config.Hosts`／`Guards`，對應 Rust `incidents.rs` 的 `app.hosts().list()` 與 `remote_guard_pending::snapshot()`）未接或讀取失敗時，該輪把 `host_disconnected`／`remote_guard_pending_restart` 標成 blind（`ObserveSources.Blind`），已開事故保留不結；只有讀得到的快照沒再看到才結案。`wire_supervisor.go` 傳 W6 的 `c.hostLinks`／`c.guardPending`（見下方 W6 段）。
- 入口邊界：P3 路由群組在 Go 服務的範圍只驗到 adapter 與 `routes.Handler`（群組開時讀 shadow DB、零 upstream 命中）。`--shadow-db` listener 直接由 Go 服務（見上面「影子 `/api`」）；不帶 shadow 的正式入口沒有 core，`supapi` runtime 為空時轉 Rust。實際入口讀 Go supervisor inbox 屬 P4 切換（`ModeLive`），尚未開票，缺口登記在 #2544。
- 給別的領域的接點：`c.rt.Maintenance`（schedules）、`Wiring.WindowHeld`（dead panes 的 maintenance_window_active）、`Wiring.RetainRuns`（stuck-turn housekeeping）、`Wiring.ObserveStatus`（`events.StatusObservers.ObserveIdleStatus`；同介面的 `ObserveAgentStatus` 屬 stuckturns）、`Wiring.BackfillQuotaLimits`（每台主機一次）。
- turn 事件訂閱用 `core` 唯一的 `c.turns`（`eventbus.TurnBus`）。

### herdr 維護窗口（#2564、#2544，`internal/runners/herdrmaint`、`internal/api/herdrmaint`、`cmd/agents-managerd-go/wire_herdrmaint.go`）

- `herdrmaint.Service`：`Active`（過期的窗口就地結束）、`OpenAs`（已有人開回 `nil`）、`Close`／`CloseAs`（`opened_at` 對得上才關）、`HerdrMaintenanceActive`。關窗口的順序固定：確認還是同一扇 → 退休沒接回的子 agent（失敗就整個回錯、窗口保留）→ 同一個交易刪窗口並寫 note。
- 到期計時與開機重讀都以 `herdr-maintenance` 名稱跑在 `c.lifetime()`，失敗依 `reconcile.RecoveryRetryDelay` 重試；復原步驟 205 `herdr maintenance arm_on_startup` 排在 release restart lease（200）之後，在 `deploy_wait` 啟動步驟（220）之前。
- 退休守門（`Guard`）沒接或讀錯：子 agent 保留並排延後對帳，不退休。`Retirer` 沒接：回具名錯誤、窗口保留。
- `pendingHerdrMaintInputs` 目前沒有待接的輸入：`UpgradeRunning` 由 `wireHostUpdates` 接到 `c.hostUp.registry.IsRunning`，`herdrrecovery` 的 `Maintenance` 因此齊了；延後對帳用 `c.lcRun.peers.Reconcile`。退休守門讀 `reconcile.RetirementBlockOn`，AGM 守門讀 `internal/supervisorowned` 的 `Load`（`GuardBotDelete`／`GuardProjectDelete` 給刪除路由的 `Guards` 用）。
- 路由逐請求檢查依賴，缺任何一項就轉 Rust：窗口三條看 `Service.Missing()`，`notify` 看 `c.lcSend.gaps()`，`resume` 看 `c.lcRun.peers` 的 `Start*` 與 `c.sup.w` 的叫醒。

### schedules 接線（W9，#2535，`internal/schedules/live.go`、`cmd/agents-managerd-go/wire_schedules.go`）

- `schedules.LiveHost` 是 `Host` 唯一的正式實作，由 `NewLiveHost(LiveDeps)` 建；`LiveDeps` 任一欄位為 nil 或 typed-nil 就回錯（`Missing()` 列出缺哪些），不存在半套的 host。
- 對照 Rust：`BotLock`＝`app.bot_lock`；`Maintenance`＝`app.window_held()`（`ports.MaintenancePort`，正式實作 `supervisor/maint.WindowPort`）；`OutcomeModel`＝`outcome::ApiModel`；`Emit`＝`app.emit`（`*eventbus.Bus`）；`PushNotice`／`PushBotUnavailable`＝`webpush::spawn_schedule_push`／`spawn_schedule_bot_unavailable_push`；`RestartIdle`＝`lifecycle::restart_bot_with(StartOpts { require_idle: true, .. })`（`clear_bot_after`，鎖內再確認閒置）；`AnnounceRevoked`＝`lifecycle::announce_revoked`（`queue.Service.AnnounceRevoked`，發 `message_added`＋`turn_updated`）；`PublishPrompt`＝`prompt::publish_prompt_message`；`EmitTurn`＝`lifecycle::emit_turn`；`Kick`＝`start_send::kick`；`ScheduleFlush`＝`schedule_flush_queued`；`Dispatch`＝`base::spawn_dispatch`；`Spawn`＝`tokio::spawn`。
- `Dispatch`、`Spawn`、`Kick` 一律跑在 daemon 生命週期 ctx（`LiveDeps.Life`，組裝端給 `c.lifetime()`），經 `appstate.Background.Go` 登記，不沿用呼叫端（HTTP 請求）的 ctx。
- `Runner.Poll` 對照 `spawn_poller`：啟動後 5 秒（`FirstTickDelay`）跑第一輪，之後每 20 秒（`TickEvery`）；tick 失敗記 warn 繼續。組裝端以 `schedules-poller`（restartable）登記到 `c.loops`。`agy_copy_sweep` 不在本單。
- `internal/api/schedules` 不再每個請求開 DB、建 runner：組裝端呼叫 `Configure(store, runner, host)`（三者皆非 nil 才生效）。沒 Configure 時，就算 `AM_GO_P2_GROUPS` 開了 `schedules`，寫入也一律 `deps.Proxy` 到 Rust。
- `wireSchedules(c)`：`schedulesFrom(c)` 逐項取 core 裡已有的同一顆實例，不另建：`Maintenance`＝`c.rt.Maintenance`；`Queue`／`Prompts`＝`c.lcSend.send` 的同名欄位；`Starter`＝`c.lcRun.start`；`Turns`＝`c.lcRun.peers.Messages()`（`messages.Service`）；`Push`＝`schedulePush` 包 `c.schedules.peers.Push()` 給的 `webpush.Service`；`Model` 在 replay 固定是 `schedules.Unclassified`（走規則，不讀 key、不連外），正式模式由 `wire_ports.go` 指派 `c.schedules.peers.ClaudeAPI`，分類與文字服務共用 `claudeapi.API`；`Base` 在 `c.schedules.peers.AgySessions` 有值時是 `schedules.NewBaseService`（`agycopy.Service` 在這裡建，用 `c.hosts.authority`、`c.hosts.identities`、`c.rt.HostExec`；種子訊息走 `c.lcSend.send.Orchestrator`），否則是 `schedules.BaseNotPorted`。
- 缺任何一項（含 `BaseNotPorted`、`sendwire.Ext` 有空欄、start／stop 的 peers 有空欄）就 `Reset()`、不登記 poller、記 info 後回 nil，整組留在 Rust，不讓 `validate()` 失敗。缺項、負責領域與要指派的欄位列在 `wire_schedules.go` 的 `schedulesGaps`：misc 的 webpush 與 claudeapi 實例；life 的 `messages.Service`、`sendwire.Ext`、start／stop peers。`c.schedules.peers.AgySessions` 由 `wire_lifecycle_sendrest.go` 指派（`transcript.Env.LoadAgy`）。`domains` 裡 `schedules` 在 lifecycle、runners、api 之後，提供者要在 `schedules` 之前指派；太晚指派的結果是留在 Rust。
- 結果分類 `schedules.APIModel` 對照 `outcome::ApiModel`：`[claude_api]` 總開關、`schedule_outcome` 用途與 key 檔任一不能用就回「不分類」（走規則）；遮罩後超過 8000 字、呼叫失敗、沒有以 `end_turn` 結束或值不合法都算 `unknown`。單次上限 10 秒，由 ctx 截止時間給：到點時帳本記 `cancelled`，Rust 記 `timeout`（`claudeapi.Options` 沒有逾時上限）。錯誤不寫 log。
- bot 讀取：`GET /api/projects/{id}/schedules`（`api/projects`）、`GET /api/schedules/{id}` 與 `…/history`（`api/c7`）的範圍由 `auth.Middleware` 判（`policyUserOrSameProjectBot`：同專案的 bot、AGM 角色、fleet operator；share bot 與其他專案回 403）。`schedules` 群組開著時由 Go 回應，沒開時通過範圍檢查的 bot 請求轉 Rust；憑證錯誤一律由 Go 回 401。使用者的讀取不看群組；child 以 parent 鏈頂端的專案判，不可跨專案。讀取不依賴正式 host。
- 模式守門：`NewLiveHost` 成功後 `schedulesModeProblem` 比對來源與 `c.rt.Mode`：有標 `PortMode` 的來源模式要一致；非 live 模式下 `Starter`／`Queue`／`Prompts`／`Push` 必須標 `PortMode`（沒標視同正式實作，會對真 pane 重啟、送鍵或對使用者送真推播）。前三者的模式取自 `c.rt.HerdrPort`，`Push` 由提供者連同 service 一起給。不一致就 `Reset()`、群組留在 Rust、記 warn。`start` 用的 `StartHerdr` client 沒有模式標記；`runwire.Base.HerdrAt` 在 `HerdrPort` 的模式與 `RuntimeSet` 不同時不給 client。
- `wireSchedules` 由 `domains` 的 `schedules` 項目在 `buildCore` 呼叫，結果放 `c.schedules.live`；來源沒接齊時 `live` 為 nil（`allowedNil["schedules.live"]`，在 `wire_schedules.go` 的 `init` 登記）。生命週期 ctx 用 `c.lifetime()`。
- 守門：`TestTheShadowAssemblyHasNoPlaceholderSchedulesHost`（shadow 組裝的 host 只可能是 `*LiveHost`，`internal/api/schedules` 不得再出現佔位型別）、`TestSchedulesWritesReachGoOnlyWithALiveHost`、`TestSchedulesStaysOnRustUntilEveryHostDependencyIsWired`。

### W6 hosts／cclass（#2525，`wire_hosts.go`、`cmds_cclass.go`）

- config：shadow 目錄下的 `config.toml`（第一次從正式資料目錄複製；正式的也沒有時由 `config.Store` 照 Rust `read_file` 寫一份預設 config，解析不了的 symlink 拒絕），`c.hosts.cfg`（`config.Store`）是唯一一顆，`rt.ConfigReader`（`config.StoreReader`）、`cclass.Runtime.Config` 與 `extaccess` 都讀它，API 寫入後立刻看得到；手改檔案只有熱重讀的區段會生效（`Store.Fresh`，見「config.toml 寫入」）；正式 `config.toml` 不寫。
- hostauth／mgr／主機輪詢一律用 #2553 在 `wireHosts`／`wireHostConns` 建的那一顆（W6 不另建）。W6 從它們取狀態：`hostwire.LocalLink{Local, Remote}` 的本機讀 `hostloops.Hooks.LocalHerdrConnected`（mgr 的 `SetLocalHerdrConnected` 與 W8 `MainConnected` 寫同一個旗標，對照 Rust `App::connected`），遠端讀 `mgr.StatusOf`（replay 一律未連線、`Error` 為 `mgr.ReplayError`）。復原步驟 80 `hosts-apply-config` 經 `mgr.Apply` 把 `[[hosts]]` 套進同一顆 hostauth。W6 交給 #2553 的掛點：`hostConnPeers.Identities`（shadow config 的 identities）與 `hostConnPeers.Events`（`hostEvents`：`HostChanged` 先 `c.hosts.paneProbes.ResetHost` 再走 `hostwire.HostChanges`，同 Rust `HostHooks::host_changed`；`ForgetHostObservations` 照 Rust `forget_host_observations` 的順序先 `tools.Cache.Forget`（偵測結果，含身份與 herdr CLI 版本），再清該主機的 remote guard 待辦；`HostRemoved` 先同上清除，再發 `host_changed{connected:false,error:"removed"}` 與 `daemon_status`，對照 Rust `HostHooks::host_removed`；`IsSharedHost`＝`hosts.FlaggedIn`（shadow config 的 `[[hosts]].shared_session`，`local` 一律 false，對照 Rust `shared_host::is_shared`）。完整的清除順序見下方 `ForgetHostObservations` 那一條。`hostauth.CachedHome(host)` 只讀快取，不探測，沒快取回 false。
- `internal/hostwire`：`Runtime`（`HostRuntime`，`session_for_run` 照 Rust port 用 host 解析）、`Connection`（`DaemonConnection`＝本機 herdr 已連）、`KindProbe`（登入 shell 探測，遠端前綴 `remote_path`；shadow 走 `c.deny` → 查不了＝放行）、`PaneReader`（`RunPaneReader`／`StyledRunPaneReader`，照 `run_pane_client`：已移交回 nil、session 對不上回 nil、styled 讀不支援 format 時退回 plain）、`Fence`（`hosts.Fence`，target epoch 在擷取時算）、`tools.Cache` 直接是 `mgr.ToolCache`。
- `ports.HerdrPort.SessionSnapshot`（`session.snapshot`）：`herdrport.Port` 照其他讀取先核對 fence 與 session、在 fence 內送出；`ReplayHerdr` 沒錄到、錄到空物件或 null 一律回錯，不回空快照（空快照會讓對帳以為 pane 全部消失）。對帳與 pane 掃描直接用 `rt.HerdrPort`。
- 共用主機的 owned（`reconcileWorld.Owned`）併入 `hostSvc.shells.OwnPanes`，同 Rust `own_shell_panes`。
- `rt.PaneProbe`＝`c.deny`：`Dump`／`ShellTree`／`ListenPorts` 一律回 `PortUnavailable` 並計一次拒絕，不包 `memproc.LivePaneProbe`（那會在 Linux 讀 `/proc`、在 shadow 看到本機實際行程與 listener）。
- default session 的連線旗標只有一份：`hostwire.Sessions.DefaultConnected` 經 `runwire.Options.DefaultFlag` 交給 W1 的 `run.DefaultConnected`，`session_connected(local, "default")`、`daemon_status.default_connected` 與 W1 的 `set_default_connected` 讀寫同一個（Rust `App::default_connected`）；值改變時經 `runwire.Peers.EmitDaemonStatus`＝`c.emitDaemonStatus` 發 `daemon_status`，`MainConnected` 也走同一個發送端。
- `internal/extaccess`：`external_access.rs` 的移植，同時是 `cclass.ExternalAccess` 與 `preview.ExternalAccess`（`c.hosts.external`）。shadow 模式的 `Listen`／`Interfaces`／`PreviewLoopback` 一律走 `c.deny`（影子模式不開對外 listener，預覽 loopback 也計一次拒絕）；復原步驟 10 `external-access-start` 以 disabled 啟動。預覽埠讀 `[preview] proxy_port`（`c.previewCfg`，和 `wirePreview` 同一個讀法），只在復原步驟 10 讀一次後固定，改設定要重啟才生效（同 Rust `start_listeners`）；預覽埠的 handler 與 `RestrictLocalPreviews` 由 `wirePreview` 指派 `c.hosts.previewHandler`（預覽反代；API 埠仍回 404）／`c.hosts.restrictPreviews`。外部連線在停用時整條關掉（含已 hijack 的連線），對應 Rust `ExternalIo`。
- `rt.ConfigProjection`＝`projection.Port{Service}`（#2510），`Service.Config` 與上面同一顆 shadow store；`Owned` 是 `hostwire.SupervisorOwned`（Rust `supervisor_owned::load`／`alert`，dedupe 鍵 `ops_alert:daemon:<reason>:<subject>:<hour>`）。`cclass.Runtime.Projection` 也指向它。
- `deps.P2GroupsEnv` 列出 `cclass` 時 cclass 群由 Go 回應，否則反代 Rust；`Emit` 推到 `c.bus`。`Shells`／`Stream`／`Login`／`ShellIDs`／`Due` 由下面的 `host_services` 接上；`Promoter` 還沒有 Go 實作，該路由回 not wired；`ShellWake` 留空（喚醒由 `hostshell.Effects` 發）。
- W8 事件輸入：`c.hostEventInputs()` 提供 `Sessions`／`RunSessions`（`hostwire.EventSessions`；replay 沒有 herdr client，`Client` 回 false）、`Restart`（`cclass.Schedule`）、`MainSession`（`[server].herdr_session`）、`MainConnected`（設 hostloops 的本機旗標並推 `daemon_status`，欄位同 Rust `emit_daemon_status`）、`RefreshHerdrVersion`（replay 略過）；`wireEvents` 直接把這六個指派到 `c.events.in`，`pendingEventInputs` 不再列它們。其餘見「events 輸入的接線」。
- 給 W1E login_prompt：`c.hosts.changes`（`hostwire.HostChanges.HostChanged`，Rust `emit_host_changed`：fence 仍有效才推 `host_changed`，接著在同一個 fence 閘內推 `daemon_status` 與該主機每顆 live bot 的 `bot_status`（依 `created_at`），用 `c.emitDaemonStatus` 與 `botStatusEmitter`，呼叫端不可再自己補發；`bot_status` 投影 `c.events.project` 建好之前那一段只記 warn）與 `c.hosts.recheck`（`hostwire.IdentityRecheck.RecheckIdentityLogin`，包 `tools.RecheckIdentityLogin`；`ClearPrompt` 只在翻成已登入時呼叫）。
- 給 W3／W4 的主機來源（主機清單、remote guard、連線狀態）：
  - `c.hostLinks(ctx)`（已接 W3 `supwire.Config.Hosts`）：`hostwire.Sessions.Links`，對照 Rust `hosts().list()`——hostauth 登記的全部主機，`local` 在前、其餘依名稱，`Connected` 讀同一個 `ConnStatus`（本機是 hostloops 的本機旗標，遠端是 `mgr.StatusOf`、在 replay 一律未連線，`host_disconnected` 會照實開）；未接線回 `hostwire.ErrNotWired`（W3 記成 blind），不回空清單。
  - `c.guardPending(ctx)`（已接 W3 `supwire.Config.Guards`）：`hostwire.GuardPending`，對照 `am_base::remote_guard_pending`（每台主機整份替換、依主機與 bot_id 排序、只在記憶體）；hostauth 的 `Removed`／`Replaced` hook 清掉該主機（Rust `forget_host_observations`）。寫入端是連上主機時的守門熱更新（`runwire.GuardRefresher`，掛在 `hostConnPeers.AfterTighten`）；shadow 不連主機，所以表一直是空的。
  - `c.hosts.identities`（`hostwire.Identities`，已接 W3 `supwire.Sources.HostIDs`）：Rust `tools::identity_for_host`——config identities＋該主機 tools 快取的 shell identities（`IdentitiesForHost`）＋內建 `ag0`，名字是 `agy` 時退回裸 agy 身份。
  - `c.hosts.authority`（`hostwire.Authority`，W4 `c.apibot.peers.Auth` 已指派）：`hostauth.Manager` 的 `Resolve`／`IsCurrent`，`ConnectedAt(fence)`＝該 fence 仍是現役世代且 `ConnStatus` 回報已連線。`mgr.Status` 不帶世代，換代瞬間由 `IsCurrent` 擋。
- 主機服務（`c.hostSvc`，`wire_hosts_baseline.go`、`wire_hosts_services.go`、`wire_hosts_login.go`）：每個有狀態的服務全行程只有一顆，別的領域從這裡取、不另建。
  - `hostbaseline.Service` 在 `wireHosts` 就建（hostloops 的偵測器、`BaselineDetected`、`host_changed` 的 `baseline`、`hostcrud` 都用它）；其餘在領域 `host_services` 建，排在 `supervisor_boot` 之後、`api` 之前，因為要用到 lifecycle 與 supervisor 的實例。
  - `hostshell.Service` 取用 `c.run.reconcile` 的 `panes`、`side`、`live`，不另建；`reconcile.Bulk`、`shellstream.Hub`、`loginassist.Assist`、`shellidentity.Service`、`quota.LoginExpiry`、`identitylogin.Service`、`toolinstall.Service`、`ghauth.Service`、`HostProbeLocks`、`quotaagy.ProbeErrors` 各一顆。W2 的對帳與額度 poller 要用這些實例。
  - 遠端 shim 補版：`internal/runners/shimrefresh`（`c.hostSvc.shims`，對照 `runners/shim_refresh.rs` 的 `spawn_remote_refresh`；腳本與輸出解析在 `internal/herdrshim`，開機掃本機 shim 在復原步驟 150）。掛在 `hostConnPeers.RefreshShims`，連上主機後在 remote purge 之後、目錄權限之前背景執行，立刻、5、15、60 分鐘各試一次，主機斷線就放棄。只換已經有的 shim。每次重取 fence，腳本經 `ports.HostExecPort`。換不動或重試用完就 `IncidentState.SetRemoteShimStale`，專家專案的主機另推 `ops_alert`；成功就清掉。影子模式不連主機，`HostExec` 也拒絕，不會寫遠端。
  - `GET /api/state` 的 `hosts`＝`c.hostsList`（`wire_hosts_state.go`，對照 Rust `api.rs` 的 `hosts_list`）：主機與順序取 `Sessions.Links`（`local` 在前、其餘依名稱，退役中的不列），每台以 `hostwire.HostChanges.View`（與 `host_changed` 同一份）為底，再補設定欄位。沒偵測過的主機 `tools`、`identities`、`shell_identities`、`tools_checked_at`、`baseline`、`claude_login_expires_at` 是 `null`，不像 `host_changed` 省略。`restart_batch`＝`c.hostSvc.bulk.RunningBatch`。
  - 影子模式：herdr 走 `c.rt.HerdrPort`，`shadowHerdrRoutes` 不給 client（取 client 計一次拒絕），腳本走拒絕的 `HostExec`，GitHub 的 HTTP 走 `c.deny`；`hostcrud` 只寫 shadow 目錄的 `config.toml`。
  - 關機：`Bulk.Close`、`hostcrud.Unbind`、`hostlogin.Reset`、`hostgh.Reset` 在 `onShutdown`；`Hub`、登入 watcher、工具安裝用 `c.lifetime()`；baseline 重試與裝置碼輪詢在 `BgTasks`。
  - `lcTurn.in` 的 `Hosts`、`Identities`、`HostEvents`、`Recheck` 在 `host_services` 指派。
  - `ForgetHostObservations` 的順序：pane_identity 的主機探測（`c.hosts.paneProbes.ResetHost`）、tools、baseline、`remote_shim_stale`、guard 待辦、額度（`c.run.quotaStore` 有值時逐鍵清並推 `quota_updated`）、claude 與 grok 的額度退避、模型清單快取（`<host>/` 開頭）、shell 白名單、登入輔助、登入提示、GitHub。全部照 Rust 清完。
  - 偵測成功後的後續 `c.hostToolsInstalled`（`hostbaseline.Deps.ToolsInstalled`）依 Rust `host_tools_installed` 的順序：`identitykind.Service.CleanupHost`、`BackfillQuotaLimits`、`Queue.BackfillOnce`。`internal/runners/identitykind` 對照 `identity_kind::cleanup_host`：把帶著別的 kind 身份的 bot 清成 NULL 並推 `bot_changed`（`managed_by='user'` 只記 warn），再刪 quota 表裡 `<kind>:<別的 kind 的身份>` 的鍵。這台沒有偵測結果或設定讀不到時什麼都不做；`c.run.quotaStore` 還沒建時只做 bot 那一半。
  - 還空著：`hostSvc.agy`（等 `c.run.quotaStore`，建好後 `wireHostAgy` 會接上 `AgyLogout`，在那之前 agy 登出轉 Rust）、`hostSvc.muse`（同樣等 `c.run.quotaStore`，建好後 `wireHostMuse` 會登錄 `quota-muse-poller`；手動刷新額度用 `RefreshMuse`，不看退避）、`agy.Probes`（額度 poller 指派）、`identitylogin.Deps.Muse`、`recheck.Unpark`（等 `quota.ClaudeProbeState`）、登入到期推播（等 `c.schedules.peers.Push`）。

### lifecycle observe 接線（go-p3 W1C，#2520，`cmd/agents-managerd-go/wire_lifecycle_observe*.go`、`internal/lifecycle/observewire`）

- `wireLifecycleObserve` 指派 `c.rt.CaptureParser`、`c.rt.Transcripts`（`observewire.RootDeps`：transcript 白名單與 codex／agy／claude home），並在 `c.lcObs` 建唯一的 `compacting.Tracker`、`sessionpaused.Tracker`、agy `Compactions`、`observed.Screen`、`observewire.Unported`。
- core 只有一顆 `hookproc.Processor`（連同 `observed.Tracker`、`transcript.Env`），由 `c.lcObs.hooks`（`obsHooks.runtime()`）在第一次呼叫時建好並快取；入口是 `ProcessFor`、`ProcessLocked`、`ClaudeWorkingReport`。
- 協作者一律經 `c.lcObs.peers`（`obsPeers`，呼叫當下才讀，讀完先放鎖再呼叫），型別見 `internal/lifecycle/observewire`。`wireLifecycleObserveBind`（`wire_lifecycle_observe_bind.go`，`domains` 的 `lifecycle_observe_bind`，排在 `runners` 之後、`api`／`projects_api` 之前）一次指派 core 已有的唯一實例：`hosts`／`hostHomes`＝`c.hosts.auth`；`sessions`／`identities`＝`pendingSessions`／`pendingIdentities`（與 pending-question 同一份轉接，replay 不讀使用者家目錄，`LocalHome` 是空字串）；`tools`＝`c.hosts.tools` 逐台快照；`queue`／`nudges`／`owed`＝`c.lcSend.send` 的 `Queue`／`Nudger`／`Owed`；`loss`／`interrupts`／`alerts`＝`c.lcRun` 的 `start`／`stop`／`alerts`；`background`＝`c.bgCounts`。`remoteHomes` 由 `wireLifecycleObserve`、`cacheClock`／`keepWarm` 由 `bindTurn` 指派；`messages`、`progress`、`claims`、`limits` 由 `wire_lifecycle_poll.go` 指派。
- 單一實例：`agybusy.Tracker` 在 bind 建一顆，同時放 `c.lcSend.peers.AgyBusy`、`c.lcRun.peers.AgyBusy` 與 `obsPeers.agyBusy`（`RetainRuns` 連動 `c.lcSend.send.Held`）；`agentrelay.Store` 由 `c.relayStore()` 建一次，announce 與 hook 認領共用；`quota.Store` 只用 `c.run.quotaStore`。observe 不自建替身。背景工作計數只有 `c.bgCounts` 一張表，`wireLifecycleRun` 建 `runwire.Base` 時就傳入，`c.lcRun.counts` 是同一顆。
- 必要依賴列在 `obsRequired`（上面 bind 指派的各項、`remoteHomes`、`agyBusy`、`relays`、`keepWarm`、`cacheClock`、`messages`、`progress`、`rt.EventSink`、`rt.TurnClose`、`rt.PaneProbe`），缺任一項時 runtime 不建，三個入口都回 `errObsNotWired` 並列出缺項，不建半套。目前只差 `messages`、`progress`。
- 非必要依賴沒接時各記一次 warn 並列在 `lifecycleObserveWiring.Missing()`，負責領域寫在 `obsFallbackNotes`：`reconcile`（呼叫當下讀 `c.lcRun.peers.Reconcile`）、`claims` 不做事；`notices` 已由 `wire_events_inputs.go` 的 `eventNotices` 接上（呼叫當下讀 `c.lcRun.peers.ScheduleCodexNoticeCapture`）；`quotaIDs` 一律未知；`quotas` 丟棄 statusline 讀到的額度；`limits` 在 `quotas` 也沒接時回錯誤、撞限保留。transcript 的回合 echo 比對直接用 `poller.TurnEchoTexts`。
- `wireLifecycleObserve` 也把 `c.events.in` 的 `HookProcessor`、`StatusProcessor`、`Receipt` 指向 `c.lcObs.hooks`（W8 的 hook inbox worker、statusline、status path 都經同一顆 runtime）；`rt.EventSink` 由 W8 `wireEventBus`、`rt.TurnClose` 由 W1E `wireLifecycleTurn`（`turnclose.Services`）指派，shadow 組裝的拒絕訊息不再列這兩項。
- `cacheClock`、`keepWarm` 由 W1E `wireLifecycleTurn` 經 `c.lcObs.peers.bindTurn` 交出 `c.lcTurn.ledger`、`c.lcTurn.keepWarm`（同一份實例，不另建；對照 Rust：`hookrecv` 寫的 `cache_clock::on_statusline` 與 `primary_keep_warm` 讀的 `statusline_at` 是同一份全域狀態）。
- hook 觀察服務（#2564 L6）：
  - `internal/lifecycle/backgroundhook`（Rust `background_hook`）：claude Stop 的 `background_tasks`／`session_crons`。快照表 core 只有一顆 `c.lcObs.hookJobs`：`Hook.BackgroundStop` 寫入，livesweep 的 `Reconcile`／`RetainHooks` 與 `runwire.Peers.HookDetails` 讀同一顆；`HookJobs` 留給手動重查（`recheck.Jobs`）。60 秒寬限用單調時鐘。
  - `internal/lifecycle/statuslinemodel`（`adopt_statusline_model`）：claude 只改該 run 的 `runs.runtime_model`（限 starting／running，別名與同家族不算分歧）；agy 走 `agylive.Record`。
  - `internal/lifecycle/childruntime`（`child_runtime`）：`Follow`／`FollowWith`／`FollowWithFast` 是 child 設定跟隨的唯一 SQL，`claudelive`、`groklive`、`agylive` 的 store 與 transcript 的 `RecordRuntime` 共用。
  - `internal/lifecycle/askanswers`（`runners::ask_answers`）：`AfterTurnEnd` 接在 hook 收尾；`AfterFallback` 由 `poller.FallbackTimers` 在終端備援收完回合後呼叫，實例在 `obsHooks.runtime()` 的 `asks`。transcript 先過 `LocalTranscriptAllowed`，再以 `transcriptread.ReadTail` 讀（不跟隨符號連結、只讀一般檔）。
  - permission Notification 直接用 core 的 `observed.Tracker.ObservePermissionNotification`。
  - 撞限標記與 API 錯誤續行提示由 `c.lcErr` 提供（L5，見「API 斷線續行提示與畫面錯誤擷取」）；`obsUnported` 目前是空的。
- 尚未接（等前面的單進 main）：真 core 回放守門（錄製樣本在 #2504）。`messages`、`progress`、`claims`、`limits`、`agyBusy` 由 lifecycle poll 指派；`hook-spool-scanner` 也由它登記。
- 對照表：`reports/go-p3-2520-test-mapping.tsv`。

### lifecycle poll 接線（go-p3 W1D，#2529，`cmd/agents-managerd-go/wire_lifecycle_poll*.go`）

- `wireLifecyclePoll` 組出全 core 唯一的 `c.lcPoll`：`messages.Service`、`poller.Service`（`ArmProgress`）、`poller.Fallbacker`、`poller.FallbackTimers`（回合結束 hook 沒來時 5 秒後看畫面，代數存在 `appstate.FallbackTimers`）、`agybusy.Tracker`、`unsentdraft.Checker`、`stuckturns.Service`、`judge.Service`／`Sweeper`／`CollisionSpawner`、`spoolreplay.Replayer`、`probews.Registry`（額度探測登記、agent 事件抑制與 pane 掃描共用這一顆，socket 由 `c.probeSessions()` 解析）。
- 背景迴圈：`stuck-turn-sweeper` 與 `hook-spool-scanner`（後者在 `knownLoops` 標 W1C，建構在這裡，所以由這裡登記）。spool 目錄跟著 `RuntimeMeta.DataDir()`，shadow 只會讀寫 shadow 根目錄。
- 交給別的領域：`c.lcRun.peers`、`c.lcObs.peers`（持鎖）、`c.lcSend.peers`、`c.events.in` 的 `TurnChanged`／`RemoteDrain`／`Fallback`／`WantsReconcile`。比它晚建的服務（send、turnerr、relay、maint、projects、pending）都在呼叫當下才讀。`c.apibot.peers` 每次接線都重建，所以 `Messages` 由包住 `apibot` 那一步的 `init` 在它建完後指派。
- `stuck-turn-sweeper` 每輪呼叫 `c.lcRun.peers.SweepChildDone`（`wire_relay_sweep.go`）。`RefreshBackgroundJobs` 由 `wireLifecycleFinish`（`wire_lifecycle_finish.go`）接到 `c.livesweep.jobs`，跟 livesweep 的 Observer 共用同一份 `bgjobsobs.Deps`；畫面讀不到時保留上次的數字。死 pane 掃描在 herdr 維護窗口開著或讀不到時不做；pane 讀不到不算消失。
- codex 的 `native_session_id` 補綁（`poller.RefreshCodexSession`）：只有同主機世代、同 pane、同 terminal 的 codex 才綁，觀察超過 5 秒作廢；`obsRequired` 沒接齊時不綁。
- 輪詢中的 pane 狀態校正走 `observed.Tracker.BeginPoll`／`ObservePoll`：token 在讀畫面之前就帶著 run 的戳記與 client（主機世代），讀完才套用，期間換主機就不套。`ObservePoll` 自己取 bot 鎖，呼叫端不可持鎖。
- 卡住重送（`poller.StallWatch`，`wire_lifecycle_poll_stall.go`）：送達 3 秒後先看一次，字還在框裡就補 Enter；到期限（本機 12 秒，遠端再加一輪 spool 掃描）畫面上完全沒有這則才重送，一個回合最多 1 次，額度記在 `turns.resend_count`；都沒用才判失敗。每一步都重新取 bot 鎖、核對 `appstate.StallTimers` 的世代、run 狀態與在飛回合；DB 讀不到就 10 秒後整輪再看，不判失敗。打過字卻證明不了的記 `delivery='unknown'`，交 `c.lcTurn.lateProof`。接在 `sendwire.Ext.ArmStall`、`events.in.Stall`、`c.lcTurn.in.Watchdogs`。
- 影子模式不送鍵：replay 的 `HerdrPort` 只記錄寫入、回成功，所以 `MayType` 在補 Enter 與認領重送額度之前就拒絕；補 Enter 當成沒補，重送記成被擋下（`typing_not_allowed`）。
- 外部回合（`poller.ExternalTurns.Begin`，`wire_lifecycle_poll_external.go`）：自己取 bot 鎖；run 要是 running 且沒有回合在飛（讀不到就不開），再用 `LiveApplyWindows.Match` 壓掉現場套用設定造成的假回合。
- 無 hook 擷取（`poller.Hookless`）：`CaptureLocked` 給已持 bot 鎖的備援計時器，`Capture` 自己取鎖，給接手既有 pane 用（`c.lcRun.captureHookless`）。grok／agy／claude 先同步對話檔，讀不到才刮畫面；codex 先看本機 rollout。`Spawn` 是轉閒置 2 秒後的對話檔同步（`events.in.Transcript`），只同步、不刮畫面。`obsRequired` 沒接齊時擷取回錯誤，不改刮畫面。
- 還沒接的列在 `pollGaps`，每列寫明等誰；程式走到時回 `ErrNotWired` 或保守預設，各記一次 warn。
- codex 結構化歷史（`wire_codexhistory.go`，`wireCodexHistory`）：全 core 一份 `codexrollout.CodexHistoryHost`，指派 `c.lcRun.peers.CodexHistory`（中斷證據）與 `c.lcSend.peers.CodexHistory`（送達證據），卡住回合的補回覆也讀這一份。開關是 `[codex_history] enabled`（預設關）。shadow 起不了 app-server，開著時每次都當成沒有證據，退回 rollout 與畫面。送達確認期間重用同一條連線，`ConfirmSubmitted` 結束時關掉。

## P3 接線 W1E：lifecycle turn（`wire_lifecycle_turn.go`，#2530）

- `c.rt.TurnControl`＝`turnports.Control`（照 Rust `AppTurnControl` 分派到 start／stop／prompt／slash，錯誤照 `map_error`）；`c.rt.TurnClose`＝`turnclose.Services`。
- keepwarm 的 TurnControl 是 `turnports.KeepWarm`：取 daemon 的 bot 鎖後重查 run 的在飛回合與 bot 的排隊回合，有就回 `TurnBusy`，沒有才用 prompt 的 `PromptExpectRunLocked`／`CompactLocked` 在同一把鎖內送（task 42）。
- `keepwarm.Windows`／`Service`／`Runner`、`cacheclock.Clock`、`lateproof.Service` 全 daemon 只有一份，在這裡建；別的領域用 `c.lcTurn.shared()`（`turnShared{Windows, Ledger, KeepWarm, Runner, Late}`）取，只收不建；lifecycle observe 的 `cacheClock`、`keepWarm` 由這裡呼叫 `c.lcObs.peers.bindTurn` 交出。
- 別的領域提供的服務走 `c.lcTurn.in`（`turnInputs`）：沒接上的欄位登記在 `pendingTurnInputs`（值是負責的單），接上的人同時刪掉那一列；未接時代理一律回 `PortUnavailable`（ArmStall／ArmProgress 只記 warn），不回成功。接到 typed nil（nil 指標包成介面）在呼叫時同樣當未接，`inputProblems()`（併在 `core.validate()`）也會報出來擋啟動。`Start`／`Stop`／`Interrupts`／`Prompts`／`Slash`／`Locked`／`Limits`／`AuthPush` 由 `lifecycle_send` 指派，`Watchdogs` 由 `lifecycle_poll` 指派；剩 `AgyAuth`（Rust `runners/agy_auth` 還沒移植）。
- 別的領域提供的服務走 `c.lcTurn.in`（`turnInputs`）：沒接上的欄位登記在 `pendingTurnInputs`（值是負責的單），接上的人同時刪掉那一列；未接時代理一律回 `PortUnavailable`（ArmStall／ArmProgress 只記 warn），不回成功。接到 typed nil（nil 指標包成介面）在呼叫時同樣當未接，`inputProblems()`（併在 `core.validate()`）也會報出來擋啟動。`Start`／`Stop`／`Interrupts`／`Prompts`／`Slash`／`Locked`／`Limits`／`AuthPush` 由 `lifecycle_send` 指派；`AgyAuth` 是 `internal/runners/agyauth.Service`（對照 `runners/agy_auth.rs`，呼叫當下才讀 `c.run.agy`）；剩 `Watchdogs`（ArmStall 還沒有 Go 實作，ArmProgress 要跟它一起給）。
- 復原步驟：70 `keepwarm rearm_windows`、110 `lateproof recover`。迴圈：`keep-warm`（每 30 秒 `Runner.Tick`；Rust 由 supervisor 控制迴圈驅動，Go 由這條迴圈驅動，W3 不要再呼叫）、`late-proof-sweep`（每 15 秒）。
- login_prompt（`internal/lifecycle/loginprompt`，對照 `am-base/src/login_prompt.rs`＋`daemon/src/runners/login_prompt.rs`）：`Registry` 是 Rust `App.login_needed` 的記憶體帳（`(host, identity)`→`{since, via}`，不存 DB），單一實例在 `c.lcTurn.loginNeed`；host 快照要帶 `login_needed` 就呼叫 `Registry.Decorate`，身份探測翻成已登入、登入協助完成時呼叫 `Clear`／`Service.ClearAndPush`，主機改指時 `ForgetHost`。`Service.OnAuthFailure`／`OnTurnOK` 接在 `turnclose.Services` 後面：回合身份照 `quota.BillingIdentity`（run 的 `runtime_identity` 優先），標記與清除都在 `RunIfCurrent` 內（舊世代不動新世代）；agy 轉給 `AgyAuth`。tools 身份表、`host_changed`、auth 推播、重探、agy auth 走 `c.lcTurn.in`，未接時不推、不重探，只記帳。
- late proof 判「框已空」先過 `delivery.Recognizers`（claude 的 cold resume／選單、agy 的阻擋對話框視為未就緒，同 Rust `delivery::box_state_within`）；agy 對話框辨識未接時 agy 一律視為未就緒，不升級。其餘用 `AppHost`：讀畫面走 `RunPaneReader`／`StyledPaneReader`，`IsScreenBusy` 用 `CaptureParser`；尚未接上時讀取回錯、parser 視為不忙。`c.rt.TurnEvents`／`EventSink`（W8）同樣在呼叫時才讀：未接時發事件回 `PortUnavailable`（只記 warn），接線順序不影響。
### live 畫面觀察（#2544，`internal/livesweep`、`internal/bgjobsobs`、`cmd/agents-managerd-go/wire_livesweep.go`）

- 對應 Rust `runners/update_watch.rs` 的 `sweep_runs` 每輪對每個 running run 順手做的觀察：`claude_live`、`grok_live`、`agy_live` 與 `runners::background_jobs::observe`。Rust 沒有獨立迴圈，Go 也不另起：`livesweep.Observer` 只提供 `Observe(ctx, run, kind, screen)` 與 `Retain(ctx, active)`，由 update watcher 傳入它已讀好的畫面（grok／agy visible 60 行、claude／codex 80 行）與完整 active ID 集合。
- 分派：grok 以畫面當 hint 呼叫 `groklive.SyncRuntime`；agy 先記背景工作再 `agylive.SyncRuntime`；claude 先記背景工作再 `claudelive.Observe`；codex 只記背景工作；沒有 pane 或不認得的 kind 不動。`Retain` 清背景工作帳、claude 基準、agy 橫幅嘗試次數。
- 讀畫面一律經 `RunPaneReader`，先依 runID 查 DB，run 存在、pane 非 NULL 且等於要讀的 pane 才以該 run 的 bot 與 `herdr_session` 讀；reader 回錯就算讀不到。core 只有一份 `lcaux.BackgroundCounts`（`c.bgCounts`），supervisor 的 idle-sleep 讀同一份。
- 每輪由正式 update watcher（#2538，`update-watcher` 迴圈，每 30 秒）呼叫：`bindLivesweep` 把 `ObserveRunScreen`／`RetainRunState` 接到 `c.observeRunScreen`／`c.retainRunState`。前者除了本 Observer，claude 另跑 prompt suggestion 的 `ObserveSweep`，codex 另跑 runtime 校正（跟額度探測共用 `c.run.probes.live`）與 prompt cache 重讀（`c.lcTurn.ledger.PromptCache()`，lineage token 寫回用 `lineage.TokenWriter`）；後者清各元件的 per-run 帳（含 compacting、cache clock、送字側、問卷、codex 換模型、blocked 原因、composer warnings）。agy 壓縮前 token 的帳與 hook 共用 `c.lcObs.agyCompactions`。
- 還缺：遠端 codex 的 rollout 讀取（`ports.TranscriptAccess.RemoteCodexRolloutRead` 尚未移植），遠端 codex 的 prompt cache 因此不會更新。閒置時補綁 codex `native_session_id`（Rust `codex_session_refresh::refresh_idle`）已由 `poller.CodexIdleBinds` 接在 `refreshCodexCacheNow` 讀 rollout 之前，每 run 至少隔 30 秒。claude 背景工作與 `c.lcObs.hookJobs` 對帳。

### 專案 git（#2564 P4，`internal/gitsh`、`internal/api/projgit`）

- `GET /api/projects/{id}/git`、`POST …/git/commit`、`…/git/push`、`…/git/pull`，群組 `projgit`（預設關）；bot 的權限照 `internal/auth` 的政策表（寫入只給使用者與 AGM 角色）。
- `internal/gitsh` 對照 `crates/am-base/src/git_sh.rs`：參數在裡面 shell-quote；本機 stdout／stderr 分開，遠端合併成 stdout、從 `__am_rc=` 標記讀結束碼。git 結束碼非 0 是資料，只有傳輸失敗與逾時（一般 60 秒、push／pull 180 秒）才回錯。
- 轉 Rust 的條件：群組沒開、沒 `Configure`、讀 commit 的 body 中途斷線。
- 接線：`projgit.New(projgit.Deps{DB, Auth, Exec, Remote})` 成功後 `projgit.Configure(service)`。依賴缺少、或 `Auth`／`Exec` 的 `PortMode` 不是 live 時 `New` 回錯，shadow／replay 因此不會對真的工作目錄執行 git。`Remote` 回主機設定（`hostauth.Manager.Resolve` 的 `Cfg`）。
- 寫入的 git 指令不跟著呼叫端斷線中止（避免留下 `index.lock`），斷線後不再執行下一步。
- core 由 `wire_projects_routes.go` 呼叫 `Configure`；影子模式的 `HostExec` 不是 live，`New` 回錯，四條轉 Rust。`Remote` 與 GitHub 偵測共用 `c.remoteHostCfg`（`c.hosts.auth.Resolve`，跟 fence 同一個來源）。

### bot 的 fork、restore、credential/rotate、pane/move-to-tab、role（#2501，`internal/api/botops`、`cmd/agents-managerd-go/wire_api_botops.go`）

- 群組 `bot-ops`（預設關）。權限照 `policy_table.go`，bot 進得來的再由 handler 判斷：`credential/rotate` 只收使用者；`role` 收使用者與同專案的專家模式管理者（規則同 Rust `expert_manager_over`）。child 憑證由 `deps` 擋下。
- 每條路由有自己的就緒檢查，缺一項就整條轉 Rust：`fork` 用 `apiBotStartGate`（同啟停路由）；`credential/rotate` 與 `/relay/spawn/{begin,finish,abort}` 共用 `spawnPermitGap`（`wire_api_spawnfence.go`：permit 與 rotation fence 在同一顆 `spawnGate`，必須同在 Go 或同在 Rust，群組 `core`、`bot-ops` 也要同時開）、`pane/move-to-tab` 看 stop service、run 授權與 `bot_status` 投影，`restore` 看遠端回收桶與分享標記，`role` 看 `apicore.Runtime` 的 `Config`、`Patching`、`Creation`。`Creation` 已接上（`wire_api_creation.go`），`Config`、`Patching` 還沒接，所以 `role` 一律轉 Rust；接上後不用再改這裡。
- `fork`：整個行程一次只做一件，斷線後在背景做完。`fork_ops` 記到哪一步，同一個 `client_request_id` 重送時從那一步接續，不會再建一顆。config 先寫、投影進 DB，啟動失敗不退回 bot，錯誤放在回應的 `start_error`。名字被用掉就換下一個可用的，不覆蓋。
- `restore`：依序鎖 bot 與它的 parent，等鎖期間關係變了就重來，三次後回 409 `parent_changed`。同名的活 bot 存在就拒絕。設定檔目錄、附件、限制分享的資料夾與遠端目錄盡力還原，失敗只記 log。
- `credential/rotate`：換 `hook_token` 與重啟 intent 在同一個寫交易，提交後舊憑證立即失效；重啟失敗不換回舊憑證，回 409 並帶 `credential_rotated: true`。憑證不進 log、回應、事件或 intent。
- 與 Rust 的差異：取得鎖或提交之後請求斷線，Go 會把剩下的步驟做完，Rust 的 handler 會停在半途。
- 影子模式：`pane/move-to-tab` 回 502（`PortUnavailable`），不動 pane；`restore` 不寫影子資料目錄以外的分享資料夾。

### pane 操作與 pane-authorize（#2486，`internal/api/panes`、`internal/runners/reconcile/panes.go`、`cmd/agents-managerd-go/wire_api_panes.go`）

- 群組 `panes`（預設關）。四條 `/api/panes/{id}/…` 只給使用者（`UserOnly`），`POST /api/pane-authorize` 只有 bot 會過（使用者回 403 `forbidden`）；child 憑證的請求由 `deps` 一律轉 Rust，`Authority` 已收 `Caller.IsChildPrincipal`，等 Go 的 auth 認得 child 才會用到。
- 轉 Rust 的條件：群組沒開、沒 `Configure`、query 解不開、path 不是 UTF-8、body 是 axum 可能拒絕的形式（`internal/api/axumjson`）。`host` 沒帶＝本機，帶空字串就照空字串查（404），重複時取最後一個。
- `Authority.Authorize` 對照 `daemon/src/pane_authority.rs`：bot、專案、run、run 的主機、session、herdr 的 pane 與 agent 清單、兩條歸屬查詢，任何一步讀不到就回錯，不放行。對 herdr 的查詢都帶同一個 host fence 與 session。
- 全 core 只有一顆 `reconcile.Panes`，由 `wireRunnersPanes` 建，跟它的 `Side` 與 `panelive.Cache` 一起放在 `c.run.reconcile`；pane 路由、`PaneScan` 與 `hostshell` 都用這一組。非 live 模式的關 pane、關 tab、focus 一律拒絕（`paneHerdr`）。
- 影子模式：`pane.focus`、`pane.close`、`tab.close` 由 `sealedPaneHerdr` 拒絕（`PortUnavailable`，回 502 `upstream`），不會回成功；`adopt` 與 `alias` 只寫 shadow 資料庫。

## P3 事件匯流排與 `/ws`（P3-0d，`internal/eventbus`、`internal/ws`）

元件在 P3-0d；接線在 W8（#2526，`cmd/agents-managerd-go/wire_events.go`）：

- `GET /ws` 經 `deps.RouteStream` 登記在 Go（`serveWS`，群組 `ws`）。只有 `core.publishWS()` 交出 `ws.Handler`（`liveWS` 非 nil）且守門通過時由 Go 服務（token 驗不過就地拒絕，不再落到 Rust）：守門看 `AM_GO_P2_GROUPS` 含不含 `ws`，影子模式（`Deps.Standalone`）一律通過。守門或資料庫守門（`deps.DatabaseReady` 只在握手前核對一次、核對完就放掉 lease，連線期間不握）沒過、或 `liveWS` 是 nil 時，新連線原樣反代到 Rust。執行檔只有 `--shadow-db` 會呼叫 `publishWS()`（寫入路由的事件進同一顆 bus；`bot_read_seen` 跟 Rust 一樣只收推播，不廣播）；非 shadow 模式不建 `core`、`liveWS` 為 nil，`/ws` 一律到 Rust，等 P4 把 `core` 掛上正式路由表。Go 的 bus 上只有 Go 自己發的事件，Rust 發的不會出現。目前只收 loopback 來源（`AllowLAN`／`Revoked` 等 W6 的 external access）。
- `publishWS()` 時 `deps.ServedByGo(GET, /ws)` 為真（清單列出 `/ws`，或沒設清單時 `ws` 群組開著；影子模式一律真），寫入路由的 `deps.EmitAfterCommit` 才改發到 Go 的 bus（`deps.Emitter.Local`）；否則維持打 Rust 的 `/internal/emit`。守門沒過時新連線轉 Rust（瀏覽器連到 Rust），但 Go 寫入的事件仍進 Go 的 bus，那段期間連到 Rust 的瀏覽器收不到這些事件。
- `ports.EventSink`／`ports.TurnEvents` 由 `wireEventBus` 最先接上（其他領域建構時就拿得到），包的是 `buildCore` 那一顆 `eventbus.Bus`；`Turns` 讀 shadow 寫池。`BotStatusChanged` 在 bot_status 投影建好前、`TurnChanged` 在對應輸入接上前回 `PortUnavailable`。
- `runners/events` 需要的跨領域依賴收在 `c.events.in`（`eventsInputs`）。**由擁有該服務的領域在自己的 `wire<領域>` 裡指派**（例 W1B：`c.events.in.Queue = …`），並同時刪掉 `pendingEventInputs` 的那一列；`validate()` 兩邊都查。
- `bot_status` 投影（Rust `App::emit_bot_status`，Go `internal/botstatus`）整個 `core` 只有一顆 `c.events.project`，由 `wireEvents` 建；`ports.EventSink.BotStatusChanged` 與 `StatusPath` 都走它，要整份 payload 的路由用 `c.events.project.Payload`。它的五個跨領域輸入收在 `c.events.status`（`statusInputs`），登記表是 `pendingStatusInputs`，規則同上（擁有的領域指派並刪列）：`Counts` 必須是 poller 寫入背景工作數的那一顆 `lcaux.BackgroundCounts`（Rust 畫面輪詢記下的「已知為 0」才會出現在 `run.background_jobs`，否則是 null）；`Overlay.CompactingSince` 必須讀 observe 用的那一顆 compacting tracker；`LimitHits` 必須與 `queue.QuotaServices`、`hookproc.Processor` 讀同一個撞限來源（否則 `limit_hit` 恆為 null）；另有 `CacheClock`、`Flags`。`Store`／`Clock`／`Events` 用 `core` 自己的 store、`rt.Clock`、bus；`Hosts` 用 `rt.HostRuntime`（W6，已接）。Rust 在開機與各背景迴圈送的 `bot_status` 由各自的領域呼叫 `BotStatusChanged`，不在本單。五個輸入都已接上（`wire_events_inputs.go`）：`c.bgCounts`、`c.lcRun.run.Overlay`、`c.lcTurn.ledger`、`apiSendNowFlags`、`c.lcErr.hits`，投影在 `core` 建好時就存在。
- `c.events.in` 目前 55 欄（28 個服務介面＋27 個函式），都已接上。全部接上、且 bot_status 投影已建好，`wireEvents` 才建 `c.events.runtime`：`StatusPath`、`CloseHandler`、`events.Global`（`GlobalHooks` 的實作）、`StatusLines` 與**唯一的** `events.Worker`，並登記三個迴圈 `events-global`、`hook-inbox-worker`（可重啟）、`status-repair`。輸入沒齊或投影沒建時 runtime 是 nil、迴圈不登記。
- events 輸入的接線在 `cmd/agents-managerd-go/wire_events_inputs.go`（`wireEvents` 開頭呼叫），一律取 core 已有的那一顆，比 `wireEvents` 晚建的在呼叫當下才讀：
  - `Observers`：`lcPoll.stuck` 的計時器＋supervisor 的 idle sleep；`Stall`：`c.state.StallTimers`（之後 arm stall 的人必須用同一顆）；`Reconcile`、`ReconcileAndAutostart`、`RequestImmediatePass` 與重連復原的 `PassLock`：`c.run.reconcile.runner`。
  - `CodexNotice` 排 500 ms 後取 bot 鎖擷取 codex 用量提示，同一顆也交給 `c.lcRun.peers.ScheduleCodexNoticeCapture`。`Transcript` 睡 2 秒、沒有在飛回合才同步。
  - `Composer`（`internal/runners/events/composerwatch.go`，對 `composer_draft_watch.rs`）與 `SessionPause`（`sessionpause.go`，對 `session_paused.rs`；另有 `Observe` 給問卷巡邏呼叫，`forced` 帳用 `c.lcObs.paused`）。agy 的對話框判讀走 `c.lcSend.peers.AgyDialog`（`agyscreen.BlockingDialog`）。
  - `RetainBotState` 清的 pane 身份探測是 `c.hosts.paneProbes`（與對帳、主機重設同一顆）。`AutoUpdateKinds` 讀 `Store.Fresh`。缺口登記在 `eventInputGaps`，各 warn 一次。
- `events.Store`（`internal/runners/events/store.go`）是 `StatusStore`／`CloseStore` 的正式實作，寫入的兩句 SQL 與 child 判斷逐字對 `daemon/src/runners/events.rs`，`LiveBotsOnHost` 對 `am-base` 的 `live_bots_on_host`（Go 只取 id）。
- 由事件引發、要活過該次訂閱的工作一律掛在 daemon 生命週期（`c.lifetime()`，關機時才取消）：pane／workspace 關閉的重試、agent 偵測後延遲 2 秒的 reconcile、herdr 版本刷新、`runtime.SubmitStatusLine`（不收 ctx，呼叫端無從傳入請求 ctx）、`runtime.WatchPane`、`runtime.SpawnGlobal`。
- 給別的領域用的入口：`c.events.runtime.SubmitStatusLine(body)`（W7 的 statusline hook）、`WatchPane(host, session, pane)`（start／reconcile）、`SpawnGlobalForHost(ctx, host)`（W6 host supervisor 連上遠端主機時）。本機主 session 與 default session 的訂閱由 `events-global` 迴圈啟動，關機時 `Registry.StopAll()` 等所有訂閱與 pane watcher 結束。
- title poller（#2538）：`events.TitlePoller`，每 4 秒對本機與連線中的主機各呼叫一次 `in.PollTitles`，主 session 不是 `default` 且 default 連線中時再掃一次 default session（fallback 為主 session）。迴圈名 `title-poller`。
- claude session watch（#2538）：`internal/claudesessionwatch`，逐條對 `daemon/src/claude_session_watch.rs`（90 秒後第一輪、之後每 300 秒）。碰機器的只有 `Real.Exec`，接線時走 `c.rt.HostExec`（shadow 下是 `denyPort`，所以不讀也不裝任何 hook，只把「跑了 180 秒仍沒 session」的告警寫進 shadow DB）。迴圈名 `claude-session-watch`。`Preflight` 已移植但還沒有呼叫端（`ShimInstallPort::claude_hook_preflight` 屬 W1A）。
- 與 Rust 相同的已知行為：補裝失敗的退避時間戳每一輪都會重蓋，巡檢不中斷時實際上不會在 1 小時後重試。
- upstream update（#2538）：`internal/upstreamupdate`，對照 `am-base/upstream_update.rs` 與 `daemon/src/runners/upstream_update.rs`。迴圈名 `upstream-update`（60 秒後第一輪、之後每 600 秒）：每個 kind 比上游與各主機磁碟版本、每個上游版本只通知一次、開了自動更新的 kind 對落後且在用的主機各試裝一次。
  - 連外與碰機器都走 port：上游版本的 HTTP 走 `ports.APIHTTPPort`（P3 固定是 `c.deny`，所以 claude／herdr／grok 在 shadow 下一律是「查不到上游」的 error 快照）、`<kind> --version` 與 `grok update` 走 `c.rt.HostExec`、`upstream-update.last.json` 與 `auto-update-attempts.json` 走 `c.rt.LocalFS`（只能寫 shadow 目錄）。
  - `CodexChangelog` 與 `ChangelogDetected`（`aiapi.KickDetected`，changelog 翻譯觸發）由 `wireUpdatesRead` 指派（見 updates-read）。`AgyLatest`、`CLIUpdate`、`AgyInstall` 由 `wireHostUpdates` 指派；上游巡邏與 cli-update 共用 `c.hostUp.watch`，update watcher 的磁碟版本快取是 `c.hostUp.disk`，grok 自更新後的版本一律重新偵測，不讀快取。
  - 自動安裝的守門，依序：非 live 模式整段不跑（不記嘗試、不發失敗通知）；這一輪開始後主機換代就不裝；嘗試紀錄寫不進磁碟就不裝（Rust 只記 warn 照裝，會每輪重試）。同一主機、kind、目標只試一次，重啟後也算。裝完主機已換代就不改快照。`upstreamInstaller` 的 `CLIUpdate`／`AgyInstall` 在非 live 模式再擋一次。
  - 遠端指令一律先帶該主機的 `RemotePathPrefix`，結束碼非 0 視為錯誤；未連線的主機不探測版本。安裝後的版本重新跑 `tools.Detect`，不讀舊快取。
  - 已移植但沒有呼叫端：開機恢復（`cliupdate`／`updatechain` 的 `RecoverAtStartup`）。登入前更新與更新鏈已由 `wireHostUpdates` 接上。
- update watcher（#2538）：`internal/updatewatch`，對照 `am-base/update_watch.rs` 與 `daemon/src/runners/update_watch.rs`。迴圈名 `update-watcher`（每 30 秒）：讀每個 running claude／codex／grok／agy run 的畫面交給觀察者（`ObserveRunScreen`），claude／codex 再比磁碟版本、上游目標與畫面提示決定 `runs.update_notice`（`UPDATE … AND update_notice IS ?` 逐字，搶輸就留新值；寫入包在 `hostauth.Manager.RunIfCurrent` 裡，主機換代就不寫）。
  - 磁碟版本以 `<kind>@<host>` 快取 300 秒並綁 host fence：換了連線（generation 變）就重讀，讀的途中 host 換掉就丟棄；探測走 `c.rt.HostExec`（shadow 下被 `c.deny` 擋，等於「讀不到磁碟版本」）。畫面走 `c.rt.RunPaneReader`（W6 未接前每輪只清帳、不觀察）。
  - claude 的上游目標取 upstream update 的快照（`Watch.LatestTargetForHost`），codex 取 `release_triage` 最大版本。
  - 每輪依 active run／live bot 清 per-run／per-bot 帳：`codexupdate.RetainRuns` 由接線直接呼叫，其餘交 `RetainRunState`（livesweep）／`RetainBotState`（`wire_events_inputs.go`）；列舉 active run 失敗的那一輪不清。
- herdr 重連復原（#2537 的 `internal/herdrrecovery`）：`cmd/agents-managerd-go/wire_herdrrecovery.go` 把 `GlobalDeps.RecoverAfterReconnect` 接成 `reconnectRecovery.Recover`，只處理本機主 session 的重連，跨重連共用一顆 `Guard`（互斥），有報告就 `Publish`。提供者 `Authority`（`c.hosts.authority`）、`PassLock`（`c.run.reconcile.runner`，與 reconcile 同一張 host pass 鎖）、`Restarter`（`RestartBotWith` 沿用原 session）、`Maintenance` 都已接上；登記表 `pendingRecoveryInputs` 是空的，任一項為 nil 時重連復原不動作。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `am_base::ws_event::WsEvent`（`kind` 是字串，沒有 enum variant） | `eventbus.WsEvent`、`eventbus.Kinds` | 幀是 `{"seq","type","data"}`；`message_added` 重新序列化成 `data,seq,type`；物件鍵排序、不做 HTML 跳脫（對齊 `serde_json`） |
| `App::emit`／`backlog`／`current_seq`、`WS_RING`、`broadcast(1024)` | `Bus.Emit`／`Backlog`／`CurrentSeq`、`RingSize`、`Capacity` | seq、ring、廣播在同一把葉節點鎖內；`turn_progress`、`build_slots_updated` 不進 ring |
| `broadcast::Receiver` | `Receiver.Poll`／`Recv` | 落後超過 1024 回一次 `LaggedError`，接著從最舊的保留事件讀；每格記剩餘未讀訂閱者數，歸零即釋放。**一個 `Receiver` 只能由一個 goroutine 使用** |
| `scrub_credentials` | `Bus` 發送前清洗 | 呼叫端的 payload 不會被改到 |
| `AppEventSink`、`AppTurnEvents`、`turn_bus` | `Sink`、`Turns`、`TurnBus` | `Sink.BotStatus`（`emit_bot_status`）接 `core` 的 bot_status 投影（W8），`Turns.Changed`（`lifecycle::emit_turn`）接 `c.lcPoll.messages.TurnChanged`；未接上回 `PortUnavailable` |
| `ws_handler`、`ws_loop` | `ws.Handler` | ping 20s、送出逾時 30s、上限 64 條、client 訊息 64 KiB、拒絕順序與本文相同 |

- 共用 fixture `godaemon/internal/eventbus/testdata/ws_frames.json` 由 Go 測試與 `daemon/src/api/ws_fixture_tests.rs` 各自斷言；`TestKindsMatchRustEmitSites` 掃 Rust 原始碼，Rust 新增事件種類時 `eventbus.Kinds` 要跟著加。
- Go 端 payload 的浮點欄位若要與 Rust 逐位元組相同（`12.0`），產生端要給帶小數點的 JSON；`float64(12)` 經 `encoding/json` 會變 `12`。
- 與 Rust 的差異：`Options.UIToken` 是 `auth.Token`，每次升級重讀（輪替後舊 token 立刻不能開新連線，已開的連線不受影響）；讀不到或空字串一律拒絕。

### 接線與切換點（尚未切）

- `/ws` 經 `deps.RouteStream` 掛 `GET /ws`（與 shell stream 同一入口，放在 `access.Guard` 後面）：**不**包 `auth.Middleware`、**不**做 `forwardToRust`（瀏覽器只能用 `?token=`，handler 自己驗，帶機器憑證回 401 `mixed credentials`）；守門與資料庫守門在握手前決定轉 Rust 或進 handler，連線期間不握資料庫 lease。
- `ws.New` 在有 `AllowLAN`、沒有 `Revoked` 時回錯誤，組裝端必須中止啟動。
- 送出迴圈跑在 HTTP handler 的 goroutine，`Background.Wait` 不涵蓋它，`http.Server.Shutdown` 也不等已升級的連線：關機時先 `Background.Stop()`，等 `Handler.Connections() == 0` 之後才能關 DB（`Decorate` 會查 DB）。
- 組裝時要給：`Background`、`AllowLAN`／`ExtraHosts`、`Revoked`（對外存取關閉時斷線，對照 `ExternalLease`）、`Decorate`（`message_added` 的 `relay_from_name` 與群集派工標示，對照 `ws_frame_text`；查詢尚未移植）。
- P2 的 `deps.EmitAfterCommit` → `/internal/emit`：`*eventbus.Bus` 的 `Emit(ctx, kind, payload) error` 與 `*deps.Emitter` 同簽名。切換時把 `deps.configuredEmitter` 改成這個方法的介面、`SetEmitter` 傳 `Bus`。要一併搬的 Rust 副作用：`bot_read_seen` 不是 WS 事件（呼叫 `webpush::on_bot_read`）、`kind_prefs_changed` 之後呼叫 `upstream_update::refresh_now`。
- 只能在 `/ws` 與所有事件來源都在 Go 時切：兩個行程各有自己的 seq 與 ring，分開發會漏事件。

## P3 時間／版本解析與 codex 讀數（`internal/rstime`、`internal/promptcache`，P3-1b）

- Rust 會解析的時間字串一律用 `rstime.ParseRFC3339`（對齊 chrono `parse_from_rfc3339`：接受小寫 `t`／`z`、空格分隔、`:60` 閏秒、`U+2212`；拒絕單位數欄位、逗號小數、24 小時以上的偏移）。Rust 用 `str::parse::<DateTime<Utc>>()`（chrono 的 `parse_rfc3339_relaxed`）解析的地方改用 `rstime.ParseRelaxed`：另外接受欄位間空白、單位數欄位、`+0000`／`+08 00` 偏移、`UTC`（不分大小寫）、帶正負號的多位數年份。Rust 用 `chrono_tz::Tz` 換算當地時間的地方改用 `rstime.InChronoTz`：chrono-tz 0.10.4 只預先算到 2099 年的轉換，2100-01-01 UTC 起固定用最後一段的偏移（例：America/New_York 一律 EST、Australia/Sydney 一律夏令），Go 的時區規則則會無限延伸。系統 tzdata 與 chrono-tz 內建版本的規則差異（例：2026f 的 Casablanca、加拿大西部）不在此對齊。版本字串一律用 `rstime.ParseVersion`（對齊 `changelog::parse_version`，各段可帶 `+`）。
- 對照 fixture `godaemon/internal/{rstime,promptcache}/testdata/rust.json`（rstime 的 `relaxed` 群組對照 chrono 的 relaxed 解析） 由 Go 測試與 `crates/am-base/src/go_fixtures.rs` 各自斷言；加案例時只寫 `group`／`in`，Rust 測試的失敗訊息會印出重產的整份檔案。
- 遮罩後的 `status_json` 用 `serdejson.Marshal` 輸出，fixture 逐位元組比對。

組裝端契約：

- 每個 daemon 只有一個 `promptcache.Store`，就是 `cacheclock.Clock.PromptCache()`；refresh、投影、lineage 回填與 keep-warm 共用它，掃除走 `cacheclock.Clock.RetainRuns`。
- 巡邏呼叫 `promptcache.Refresher.RefreshCodex`：先把累計寫回 lineage（`lineage.TokenWriter`），再依 `changed` 發 `bot_status`。非本機的呼叫端用 `Store.SpawnRemoteOnce` 包起來。
- 啟動時 `lineage.SetSessionTotals(store)`，lineage create／advance 讀到 rollout 後回填同一個 Store。
- 遠端讀取節流用注入的 `ports.Clock`。

## P3 supervisor inbox 地基（P3-0m，`internal/supervisorinbox`）

對照 Rust `crates/am-base/src/supervisor_inbox.rs`。供 supervisor store（P3-3a）、judge stuck（P3-2h2）、setup 共用。

- 寫入只走 `db.CoreStore`：`PushInbox`／`PushInboxIfLive`／`PushOpsAlert`／`AddNote` 自己開一次 `Write`，寫成功後才通知觀察者；`PushInboxTx`／`PushInboxIfLiveTx`／`AddNoteTx` 寫在呼叫端交易裡、不通知（對應 Rust 的 `push_inbox_tx`）。
- 去重 key 與 Rust 一致：`INSERT OR IGNORE` 撞 `event_key` 回 `inserted=false`，不是錯誤。
- JSON 一律經 `serdejson.MarshalSorted`（鍵排序、與 `serde_json::Value::to_string` 同位元組）；`ToJSON` 的 key 集合與 Rust `Assignment::to_json` 相同。
- 觀察者 `SetInboxObserver` 只有第一次設定有效（對應 `OnceLock`）。
- 狀態表 `OpenStates`／`StalledStates`／`ExecutingStates` 與 `SQLList` 與 Rust 同值；`inbox_test.go` 的 `TestStatesMatchRustSource` 會讀 `crates/am-base/src/supervisor_inbox.rs` 比對，改了 Rust 那邊 Go 測試就紅（`scripts/ci-rules.tsv` 已對到 go）。

| Rust | Go | 備註 |
|---|---|---|
| `SUPERVISOR_ID`、`EXECUTING_STATES`、`OPEN_STATES`、`STALLED_STATES`、`sql_list` | `SupervisorID`、`ExecutingStates`、`OpenStates`、`StalledStates`、`SQLList` | 同值 |
| `short_hash` | `hosts/baseline.ShortHash` | 已存在且同為 FNV-1a 64、12 碼，不重複實作 |
| `Assignment`（`FromRow`）、`to_json`、`is_notice`、`dispatch_crid`、`ownership`、`is_open`、`is_executing` | `Assignment`、`ToJSON`、`IsNotice`、`DispatchCRID`、`Ownership`、`IsOpen`、`IsExecuting` | 欄位與 `SELECT` 清單對齊 `schemaguard/fresh.sql`；`mission_*` 欄位 Rust 也未讀，Go 不讀 |
| `assignment`、`assignment_by_crid`、`assignment_by_turn`、`unsettled_assignments` | `AssignmentByID`、`AssignmentByCRID`、`AssignmentByTurn`、`UnsettledAssignments` | 排序與 `LIMIT 1` 同 SQL |
| `push_inbox_tx`、`push_inbox`、`push_inbox_if_live` | `PushInboxTx`、`PushInbox`、`PushInboxIfLive`（＋`…Tx` 變體） | Rust 的 `&Value` payload 改為 `map[string]any`（現有消費端皆為物件）；`Option` 欄位為 `*string` |
| `bots_live`、`claim_ownership`（`CLAIM_OWNERSHIP` SQL 原文） | `BotsLive`、`ClaimOwnership` | 空清單送 `[]`，不送 `null` |
| `set_inbox_observer` | `SetInboxObserver` | `atomic.Pointer` 第一次 CAS 成功才生效 |
| `push_ops_alert`、`ops_alert_payload` | `PushOpsAlert`、`OpsAlertPayload` | 同樣的五個固定欄位，之後才覆寫 `extra` 的同名鍵（與 Rust 順序一致） |
| `add_note`、`add_note_tx` | `AddNote`、`AddNoteTx` | body 以排序 JSON 寫入 `supervisor_notes` |

- 測試對照：Rust `test_short_hash_stability` → `TestShortHashStability`（另加 FNV 黃金值）；`test_sql_list` → `TestSQLList`；`ops_alert_payload_matches_the_old_hand_written_shapes` → `TestOpsAlertPayloadMatchesHandWrittenShapes`。新增測試覆蓋去重、存活判斷、通知時機、交易回滾、排序與 null 欄位。
- 未移植：Rust 無對應的 `Assignment` 寫入（建立、狀態轉移）屬 P3-3a supervisor store，本單不含。`ConfigReader` 與 migrate 不在此範圍。

## P3 畫面解析（`internal/lifecycle/screen`，P3-2c，#2467）

Rust ↔ Go 對照（`crates/am-lifecycle/src/lifecycle/screen.rs`）：

| Rust | Go |
|---|---|
| `clean_screen` | `screen.CleanScreen` (`reply.go`) |
| `extract_reply` | `screen.ExtractReply` (`reply.go`) |
| `last_prompt_echo_text`／`after_last_prompt_echo` | `screen.LastPromptEchoText`／`AfterLastPromptEcho` (`echo.go`) |
| `codex_limit_hit_line`／`codex_usage_notice_lines` | `screen.CodexLimitHitLine`／`CodexUsageNoticeLines` (`codexlimit.go`) |
| 游標、指紋、echo 切片 (`cursor`) | `screen.TailHash`、`SliceAfterCursor`、`SliceAfterSentEcho`、`Fingerprint` (`cursor.go`) |
| grok 橫幅與限額選單 | `screen.GrokLimitWindow`、`GrokLimitNoticeLines` (`grok.go`) |
| `box_state`／`composer_text`／`pane_awaits_input`／`strip_grok_decor` | `composer.BoxStateFor`、`ComposerText`、`PaneAwaitsInput`、`StripGrokDecor` |
| `is_activity_shape` | `capture.IsActivityShape` |
| `idle_threshold`／`stall_reason` | `poller.IdleThreshold`、`poller.StallReason` |

已知差異與約定：

- `ExtractReply(kind, text, parser) (string, bool, error)`。codex、grok 不用 parser，直接回傳。claude 分支要求注入 `ports.CaptureParser`；parser 為 nil 時回 `ErrNoClaudeParser`，不 panic，也不退回 `CleanScreen`（呼叫端若退回會把介面殘留當成回覆）。冷恢復選單（`tuiprompts.ColdResumeChoice`）命中時 claude 直接回 `("", false, nil)`。
- Rust `extract_reply` 的 claude 分支讀靜態 `crate::capture::claude::PARSER`（`crates/am-base/src/capture/claude.rs`，505 行）。Go 尚未移植這個 parser，所以 claude 萃取**要等 capture parser 移植後才算完成**；在那之前 claude 的萃取測試列為 deferred，不算通過。
- 測試常數取自 Rust 原字串：`composer/rust_screen_fixtures_test.go` 由 `screen.rs` 字面值生成（Rust 行尾 `\` 續行、`\u{…}` 逸出已處理）；ANSI 快照放在 `composer/testdata/`。
- `screen` 內 `CodexMainConversation` 只在 codex 分支套用；`grok` 無 reply marker，萃取一律 `none`。

歸屬（未在本單）：以下函式依賴 poller 與 lifecycle 層，接手單 **#2468（P3-2p，son-M-clau-4）**：`live_reply`、`screen_reply`、`codex_partial_reply`、`strip_echoed_prompt`、`is_clipped_echo`、`prompt_never_reached_screen`、`live_activity`、`live_alert`、`is_shredded`、`composer_holds_prompt`、`pane_still_busy`、`is_tool_progress`。對應測試在 `reports/go-p3-2c-test-mapping.tsv`，`status` 為 deferred 且 note 以「接手 #2468」開頭。

## P3 核心窄介面（`internal/ports` 與 `internal/ports/portstest`）

`godaemon/internal/ports` 是 P3 狀態機的共用契約層（只依賴 Go 標準庫，零循環依賴）。所有測試與回放替身置於子套件 `godaemon/internal/ports/portstest`，避免 fake 進正式 binary 或被正式組裝誤引。取消錯誤一律透過 `PortError.Cause`／`TurnError.Cause`／`LcError.Cause` 與 `Unwrap()` 保留原始 `context.Canceled`／`context.DeadlineExceeded`。

### 正式實作與 Replay 實作的切換點（`RuntimeSet`）

切換點統一收斂在 `ports.RuntimeSet`（不另設重複的 `LifecycleHost`/`SupervisorHost` 聚合介面）：

- 每個實作都必須實作 `ModeMarker`（`PortMode() Mode`），宣告自己是 `ModeLive` 或 `ModeReplay`。
- `DBContext` 另提供 `IsShadow() bool`，由 `db.IsShadow(*sql.DB)` 回答：只有 `db.OpenShadowRW` 開出的寫池為真。

### 隔離影子寫池（`db.OpenShadowRW`，P3-0b）

- `OpenShadowRW(shadowPath, liveDataDir)` 拒絕開啟的情況（預設資料目錄是 `$AM_DATA_DIR` 與 `~/.config/agents-manager` 兩個，都先 `EvalSymlinks` 再比對）：`shadowPath` 不是非空絕對路徑、`liveDataDir` 不是非空絕對路徑、正式 DB stat 不到、解析符號連結後路徑含 `%`／`?`／`#`（SQLite `file:` URI 會解碼，字面路徑與實際開啟的檔案會不同）、shadow 不是一般檔案或 Nlink≠1、不在 `os.TempDir()` 之下、在正式資料目錄或任一 daemon 預設資料目錄之內、與正式 DB 是同一個檔案、旁檔 `-wal`／`-shm`／`-journal` 存在且是符號連結或 Nlink≠1。暫存根是 `/`，或涵蓋 `$HOME`（即 `$HOME` 在暫存根之下）也拒絕。只開已存在的檔案，不建檔。
- `RWDSN` 與 `DSN` 本身也拒絕 `%`，正式路徑同樣受保護。
- 只在這個 shadow 驅動上解除 `forbiddenWriteTables` 禁區表；DDL、`ATTACH`/`DETACH`、帶參數的寫入型 PRAGMA 照樣拒絕。正式 `db.OpenRW` 的驅動與禁區表守門不變。
- `db.CoreStore`（`NewCoreStore` 只接受 shadow 寫池）用 `Read(fn)` 與 `Write(ctx, fn)` 取得 `CoreConn`。**`Write` 的回呼內只能使用傳入的 `q`（即交易 `*sql.Tx`），禁止呼叫 `s.Read`、禁止另開 `CoreStore` 方法**：寫池只有一條連線，交易持有它時再要連線會卡住直到逾時。`Read` 只在交易外使用。
- 核心表是帶型別的 struct（`Bot`／`Run`／`Turn`／`Message`／`Conversation`，欄位照 DDL，nullable 欄位用指標，INTEGER 用 `int64`）。`Insert` 寫入 struct 的全部欄位，因此不可用零值struct直接插入：請用 `NewBot`／`NewRun`／`NewTurn`／`NewMessage`／`NewConversation` 建構，它們把 DDL 的預設值（如 `manager_use=1`、`auto_resend=1`、`args_json='[]'`）填好，`TestConstructorsReadBackAsTheDDLDefaults` 證明插入後讀回與 DDL 預設一致；`Fetch`／`Replace`／`Remove` 以 `id` 操作；`Patch` 以 `db.Row`（欄名→值）部分更新，欄名不在 struct tag 裡就拒絕。`Message` 的 `Seq` 是 `rowid`，只讀。`TestCoreRecordStructsMatchTheDDL` 逐欄比對 struct 與 DDL 的名稱、可空性與型別。
- `RuntimeSet.Validate()` 逐欄檢查：(1) 非 nil 且非 typed-nil（`reflect` 檢查）；(2) 每個實作的 `PortMode()` 必須與 `RuntimeSet.Mode` 一致（擋住 Live 混進 Fake、Replay 混進真 herdr/DB）；(3) `ModeLive` 強制 `DB() != nil && !IsShadow()`，`ModeReplay` 強制 `IsShadow()`。
- `portstest.NewFakeHost(...).RuntimeSet()` 提供單測用全套 `ModeReplay` 替身與跨 port 全域有序 `CallLog`；多步驟錄製回放的 `ReplayHerdr`/`ReplayLLM` 實作歸 P3-0f（實作同一組 `ports` 介面並回報 `ModeReplay`）。
- 下游單擴充新領域介面時，於 `internal/ports` 新增窄介面並加進 `RuntimeSet` 與 `Validate()` 清單，同時在 `portstest` 補對應 fake。

### 已於 P3-0a 實作之對照表（Rust → Go `internal/ports`）

| Rust 來源 | Go `internal/ports` | `portstest` 替身 | 備註 |
|---|---|---|---|
| `am_core` 值型別、`PortError`、`TurnError` | `types.go` 同名型別／錯誤 | — | 錯誤均含 `Cause` 與 `Unwrap()` |
| `am_base::lc_error::{LcError, PromptOut, StartOpts, QueueClass, Revoked}` | `LcError`（10 種 `LcErrorKind`＋`HTTPStatus()`＋`IsRetryable()`）與同名型別 | — | 完整保留 409/422/403/503 JSON body 分類 |
| `am_ports::Clock`＋`tokio::time::{sleep, Instant}` | `Clock`（`Now`/`NowUnixMS`/`MonoNow`/`Since`/`Sleep`/`After`/`NewTimer`） | `FakeClock` | `BlockUntilWaiters(n)`、`Advance`/`AdvanceWithWaiters` 依 deadline 逐一推進；`Stop`/`Reset` 清空通道舊值對齊 Go 1.27 |
| `am_ports::DbContext`、`capabilities::Db` | `DBContext`（含 `IsShadow()`） | `FakeDBContext` | 區分 live 與 P3-0b `OpenShadowRW` |
| `am_ports::BotLock`、`capabilities::BotLocks` | `BotLock`（`LockBot`、`TryLockBot`、`LockBotsInOrder`）、`BotLockGuard`（`BotID()`/`Held()`/`Unlock()`）、`BotLockSet`（`BotIDs()`/`Guard(bot)`/`Unlock()`） | `FakeBotLock` | 等鎖期間支援 `ctx.Done()` 取消；持鎖證明可型別傳遞 |
| `capabilities::Cfg`（唯讀快照＋`[agents]` 熱重載） | `ConfigReader`（`Path`/`Snapshot`/`AgentsFresh`/`Identity`/`Host`，含 `AgentsConfig`/`CodexConfig`/`JudgeConfig`） | `FakeConfigReader` | 正式實作 `internal/config.StoreReader`（包組裝端唯一的 `config.Store`）；`internal/config.Reader`（P3-0l，只讀不寫檔）供不開 store 的呼叫端用，兩者共用熱重讀。`IdentityInfo` 含 `Kind`／`Args`；`[[identities]]` 缺 `name` 或 `kind` 欄位與 Rust 一樣載入失敗，訊息 `parse <路徑>: missing field \`name\``／`\`kind\``；空字串兩邊都接受 |
| `am_ports::EventSink`、`capabilities::{Emit, BotStatusEmit}` | `EventSink` | `FakeEventSink` | unexported 欄位＋`EventsSnapshot()` |
| `am_ports::TurnEvents` | `TurnEvents` | `FakeTurnEvents` | 內部回合完成／投遞事件 |
| `am_ports::HostRuntime`、`capabilities::HerdrRoutes` | `HostRuntime` | `FakeHostRuntime` | `HostFence` 與 bot/run session 路由 |
| `am_base::hosts::HostManager` 的權威部分（`fence`、`is_current`、`claim_publish`、`home_for_fence`） | `HostAuthority`（`Fence`/`IsCurrent`/`ClaimPublish`/`Home`），正式實作 `internal/hostauth` | `FakeHostAuthority` | `Fence` 領號（`HostFence.Ticket`），`HostRuntime.CurrentFence` 不領號（`Ticket` 為 0，不能發布）；比較兩個 fence 的權威一律用 `SameAuthority`，不用 `==`。要發布觀測的呼叫端先 `Fence` 再量測，`ClaimPublish` 在持有被發布狀態的鎖內呼叫。號碼與已發布值每條連線各一份：重連沿用、換設定歸零。`Home` 遠端讀不到就回錯，不借用本機 HOME（P3-0i） |
| `am_config::expand_home` | `config.ExpandHome`（`internal/config`，非 ports） | 純函式，表格測試 | `internal/api/lineage` 與 `internal/tools` 的私有副本已改用此函式（P3-0i）；`internal/tools` 的 `Identity` 改為 `config.IdentityCfg` 的別名，`Authority` 改用 `ports.HostAuthority`（錯誤視為非權威，fail closed） |
| `internal/herdr` 實戰操作＋`events.subscribe` | `HerdrPort`、`HerdrSubscription`（pane/agent/workspace/tab/subscribe） | `FakeHerdrPort`、`FakeHerdrSubscription` | 支援畫面佇列（busy→idle）、錯誤佇列與鎖內有序 `CallLog` ；`HerdrProcessInfo` 照 herdr 線上格式（`argv`／`argv0`／`pid`，對應 Rust `herdr::ProcessInfo`），`Command()` 比照 Rust `argv.join(" ")`、argv 空時退回 `argv0`；shadow replay 的 `PaneProcessInfo`／`PaneShell` 都讀 Rust 錄製的 `pane.process_info`（`process_info` 包一層或不包皆可） |
| Rust `daemon/src/app_ports_p4.rs` 的 `AppHerdrPort`（`actual_fence`／`fenced_client`） | `HerdrPort` 正式轉接層 `internal/herdrport.Port`（包 `internal/herdr.Client`） | 假 herdr socket（`herdrport/port_test.go`） | `Routes.HostClient`（主機連線，`Ping` 用）、`Routes.SessionClient`（對應 `herdr_for_host_fence`）由組裝端提供；主機沒設定 `PortNotFound`、fence 過期或 session 不是現行 `PortConflict`，都在送出前擋下；herdr 的錯誤一律 `PortUnavailable`（同 Rust `PortError::Unavailable(e.to_string())`），`Cause` 保留原錯誤，`herdr.NeverApplied` 照樣判得出；找不到的 pane／agent／workspace／tab 沿用 client 的 `nil`／`false`。只用 `IsCurrent` 判 fence、不取 authority gate：`RunIfCurrent` 回呼裡會呼叫這個 port，巢狀取讀鎖在有 writer 等待時會死鎖。`HerdrPaneInfo` 的 `Label`／`Dead`／`PID`／`ExitCode` 與 `HerdrPaneRead.TailHash` herdr 不提供，留零值 |
| Rust `HerdrClient::workspace_close`、`quota_claude::probe_client`（本機 `am-quota` session） | `herdrport.Port.WorkspaceClose`／`EnsureProbeSession`（`herdrport/probe.go`） | 假 herdr socket（`herdrport/probe_test.go`） | 兩者都照其他 RPC 先核對 fence、在 fence 內送出。`EnsureProbeSession` 只接受本機（其他主機 `PortInvalidInput`）：對 `Routes.SessionClient("local", "am-quota")` 的 client ping，通了就回；不通就呼叫 `Port.Probe.Start`（正式接 `herdrport.StartProbeServer`＝`/bin/sh -lc "exec herdr --session am-quota server"`，同 Rust）一次，之後每 500ms ping 一次、最多 30 次，仍不通回 `PortUnavailable`。沒接 `Probe.Start` 時不啟動、直接回 `PortUnavailable`；等待中 fence 過期回 `PortConflict`。組裝端的 `Routes` 必須替 `("local", "am-quota")` 回 `herdr.SessionSocket(home, "am-quota")` 的 client，否則是 `PortConflict` |
| Rust `probe_ws` 的登記 key（`client.socket_path()`，`quota_claude.rs` 的 `sweep_probes_with`／`Probe::open`） | `quota.HerdrProbeClients.Sockets`（`ProbeSockets`）→ `HerdrProbePane.SocketPath`；正式解析 `ports.HerdrPort.ProbeSocket`（`herdrport.Port`）；`ReplayHerdr` 沒有 socket，一律回 `PortUnavailable` | `runners/quota/herdrprobe_test.go`、`probe_restart_test.go`、`probews/sessions_test.go`、`herdrport/probe_test.go` | 探測 workspace 登記在 `probe-workspaces.json` 的 `socket` 欄位是 herdr client 連的 socket 路徑（與 Rust 同一個值，Rust 留下的殘留重啟後才對得上；同號 workspace 在不同 socket 互不相干），不是 `host/session`。`HerdrProbeClients` 沒接 `Sockets` 時，在 `EnsureProbeSession`／借遠端 session 之前就回錯；解析失敗或空字串也不開探測。`probews.Sessions` 把事件與 pane 掃描手上的 `(host, session)` 換成 socket 後再查 `IsProbe`（執行中＋30 秒寬限，agent 事件抑制用）／`IsOurs`（另含未關殘留，pane 掃描用） |
| Rust `drafts::clear_shell`／`clear_keys`、`panes::announce_if_changed`、`App.pane_live`（`LiveCache`）、`shell::client_for` | `api/drafts.ClearShell`／`ClearKeys`、`reconcile.Side`（實作 `PaneSideEffects`）、`internal/panelive.Cache`、`herdrport.Hosts.ClientFor`（實作 `reconcile.PaneHosts`） | shadow DB 與假依賴 | 清草稿沿用 `put` 的清空 SQL（逐字守門），留墓碑、rev 加一、發 `draft_updated`（`client_id` 空），已空的不發；`announce_if_changed` 的指紋 SQL 逐字照 Rust，每台主機第一次只記基準，真的變了才發 `panes_changed {host}`（Go 用 FNV 取代 Rust `DefaultHasher`，指紋只在行程內比較）；`pane_live` 只快取 `ReadOnly`、`LIVE_TTL` 3 秒，`Forget` 給關 pane 用；`client_for` 照 Rust 順序拒絕：主機沒設定 `LcNotFound("host")`，沒 session／沒連上／session 沒設定 `LcUpstream`（訊息逐字），再取現行 fence 交給 `herdrport.Port`。`live_verdict` 本體留給接線單 |
| `am_ports::{RunPaneReader, StyledRunPaneReader}` | `RunPaneReader`、`StyledRunPaneReader` | `FakeRunPaneReader` | 支援佇列回傳純文字／ANSI 畫面 |
| 遠端 SSH／本機 shell 執行與私有檔讀寫 | `HostExecPort`（`Exec`/`WritePrivateFile`/`ReadFile`） | `FakeHostExecPort` | 對應 `hosts` SSH 與 `SetupShareServices` 寫檔；正式實作見下節（P3-0j）|
| Rust `am_base::atomic_file`、`platform::unix` 本機寫檔、`linux_proc.rs` 的 `/proc` 讀取、`pane_probe` 的檔案讀取 | `LocalFS`（`ReadFile`/`ReadDir`/`Stat`/`Lstat`/`OpenRegular`/`OpenFollow`/`StatIdentity`/`Readlink`/`Chmod`/`Rename`/`WriteFileAtomic`/`Remove`/`OpenAppendPrivate`/`LockExclusive`） | `FakeLocalFS`（記憶體檔案系統，`Seed`/`Symlink`/`Mkdir`/`Fail`/`SetErr`/`SetData`/`SetIdentity`/`SetLinks`/`AfterRead`） | 正式實作 `internal/localfs`（直接 os）；錯誤保留 os 語意（`errors.Is(err, fs.ErrNotExist)`） |
| `am_ports::CodexRolloutAccess`＋grok/claude/agy transcript | `TranscriptAccess` | `FakeTranscriptAccess` | 涵蓋 codex rollout 與各 CLI session transcript |
| `daemon::pane_probe::PaneProbe` | `PaneProbe`（`Dump`/`ShellTree`/`ListenPorts`） | `FakePaneProbe` | 區分讀不到（`ok=false`）與空清單 |
| `runners::pane_identity::ProcEnvHook` | `ProcEnv`（`ReadEnv`） | `FakeProcEnv` | 行程環境變數讀取 |
| `am_base::kind_probe::KindProbeHook` | `KindProbe`（`ProbeKind`） | `FakeKindProbe` | CLI 執行檔預檢 |
| `am_ports::CaptureParser` | `CaptureParser` | `FakeCaptureParser` | 加鎖防 race |
| `am_ports::QuotaAccess` | `QuotaAccess` | `FakeQuotaAccess` | 深拷貝防底層共用，寫入記錄進 `CallLog` |
| `am_ports::SystemMessageWriter` | `SystemMessageWriter` | `FakeSystemMessageWriter` | 零值安全＋`idempotencyKey` 冪等 |
| `capabilities::BgTasks` | `BgTasks`（`Go`/`Wait`） | `FakeBgTasks` | 背景 goroutine 生命週期追蹤 |
| `capabilities::{DataDir, ExePath, ListenPort, BootId, Isolation, Shutdown}` | `RuntimeMeta` | `FakeRuntimeMeta` | `BotDir` 強制 `ValidID` 驗證 |
| `am_lifecycle::judge` 上游 LLM | `JudgeLLM` | `FakeJudgeLLM` | 決定性佇列回應 |
| `send_ports::MaintenancePort`（`WindowHeld{Resource,Owner,Fence,ExpiresAt}`／`WindowUnreadable{Resource,Error}`） | `MaintenancePort` | `FakeMaintenancePort` | 欄位逐一對齊 `send_ports.rs`，區分無窗口／持有（409）／讀不到（503） |
| `am_lifecycle::turn_close::TurnCloseServices` | `TurnCloseServices` | `FakeTurnCloseServices` | 回合結算 auth 失敗／成功／清限額 |
| `am_ports::TurnControl` | `TurnControl` | `FakeTurnControl` | 供 `primary_keep_warm` 等呼叫端使用 |
| `am_supervisor::ports::TurnOps` | `SupervisorTurnOps` | `FakeSupervisorTurnOps` | `StartBotLockedWith`/`StopBotLockedIfIdle` 強制傳入已持鎖之 `BotLockGuard` |
| `am_supervisor::ports::QuotaOps` | `SupervisorQuotaOps` | `FakeSupervisorQuotaOps` | 含 `QuotaReading` 與具名 `QuotaSnapshot` |
| `am_supervisor::ports::{JudgeOps, HostProbes, LocalAccountView, IncidentState, BotLamp, ControllerRuntime, CandidateSwitch, DaemonConnection, ConfigProjection}` | 同名 9 個介面 | 同名 `Fake*` | `DeployBehind` 採具名 `DeployBehindInfo` |

### 本機 I/O 與 HostExec 正式實作（P3-0j）

- `ports.LocalFS` 的正式實作在 `internal/localfs`，只有它與 `internal/hostexec` 直接呼叫 os。`portstest.RunLocalFSConformance` 同時跑 fake 與 os 實作。
- `WriteFileAtomic`：`O_EXCL` 建立 `.<name>.am-tmp.<pid>.<seq>`（撞名最多重試 16 次，失敗回 `ErrExist`）→ 寫入 → 設權限 → fsync → rename → 目錄 fsync。只刪除本次自己建立的暫存檔，撞名的既有檔案不動。Windows 一律回 `unsupported_on_windows`，直到補齊 owner-only DACL 與替換重試。
- `ReadFile` 只讀一般檔：先以 `O_NONBLOCK` 開檔，再檢查 fstat；FIFO、裝置、socket 立即回錯，不阻塞。`maxBytes>0` 時截斷。
- 路徑限制：`LocalFS` 不強制根目錄邊界。接受外部路徑的呼叫端必須先自行限定允許的根，`filepath.Clean` 或先 `Lstat` 再開檔都不足以防止 symlink 競態。
- `internal/hostexec` 實作 `ports.HostExecPort`（`ModeLive`）：
  - 圍欄：`HostFence.Generation` 必須等於目前世代，否則 `PortConflict` 且不執行（同名主機換設定後，舊請求不會打到新主機）。
  - `local` 走 `/bin/sh -c`，以 `setsid` 隔離；遠端無 stdin 資料時照 Rust `ssh_exec` 執行 `/bin/sh -s` 並把 script 放進 stdin，有資料時照 `ssh_exec_stdin` 把 script 放 argv、資料放 stdin。
  - SSH 目標與選項照 Rust 驗證（`hosts.SSHTargetProblem`／`SSHOptsProblem`）：目標不得以 `-` 開頭或含空白控制字元；`SSHOpts` 只收 `-i`、`-o Key=Value`（白名單鍵）、`-4`／`-6`／`-q`。
  - 成功回傳需要程序退出且 stdout／stderr 讀到 EOF（對齊 Rust `sh_local_capture`），整段受 deadline 與取消控制。逾時或取消後程序群組收到 SIGKILL 並回收，`DrainTimeout`（預設 1 s）只限這段收尾；超過即關閉管線，已擷取的輸出保留在 `ExecResult` 內一起回傳。程序回收超過 `ReapTimeout` 也會返回。
  - caller deadline 與 port 的 `DefaultTimeout`／`PutTimeout` 取較短者。
  - stdin 寫入失敗且退出碼為 0 時回 `PortFailed`（對齊 Rust `run_with_stdin` 的錯誤順序）；非零退出仍以 `ExitCode` 回傳。
  - 遠端 `WritePrivateFile`：目標必須是絕對路徑、不含換行；目標是目錄、非一般檔或 symlink 一律拒絕且不動目標；`umask 077` 下以 `set -C` 排他建立暫存檔、寫完後 `chmod` 成最終權限（`0400` 可用）再 `mv` 替換。
  - 遠端 `ReadFile` 要求 `0 < maxBytes <= MaxOutput`，以 `head -c` 讀取。
- 錯誤分類：逾時／取消 → `PortUnavailable`（`Cause` 保留 `context.DeadlineExceeded`／`Canceled`）；ssh 退出 255 → `PortUnavailable`；未知主機或檔案不存在 → `PortNotFound`；圍欄不符 → `PortConflict`；設定或路徑不合約 → `PortInvalidInput`；啟動失敗 → `PortFailed`。
- 輸出上限 `MaxOutput`（預設 8 MiB／串流），超過即丟棄並設 `StdoutTruncated`／`StderrTruncated`；單次 `Exec` 可用 `ports.WithExecOutputLimit(ctx, n)` 覆寫。`Stdout` 保留原始位元組（Rust 端是 `from_utf8_lossy`），移植呼叫端時要自行處理。
- `Port.Stream`：遠端串流（分享下載用），`Close`／ctx 取消會殺掉程序群組並打斷進行中的讀取；詳見「分享 bot 的遠端檔案…」段四。
- 已知捷徑：Windows 上 `hostexec` 回 `unsupported_on_windows`（與 Rust `local_shell_output` 相同）；ssh ControlMaster 不在此層，由 hosts 監督者負責；`ssh` 以 argv 傳遞指令，超過單一參數上限的指令會被核心拒絕（需要資料時走 stdin 路徑）。

### 開檔 handle、檔案身份與互動式子行程（P3-0k）

- `LocalFS.OpenRegular` 照 Rust `transcript_read::open_regular`：只開一般檔、拒硬連結；路徑含 `projects`／`sessions` 時，該目錄必須是帳號目錄底下的真目錄，其下逐層 `O_NOFOLLOW`；其他路徑只拒最後一段是 symlink。Windows 一律回 `unsupported_on_windows`（fail-closed）。
- `FileHandle.ReadAt(offset, n)` 最多回 `n` bytes，只有到檔尾才會短少，不回 `io.EOF`；需要 `read_exact` 語意的呼叫端自己比長度。
- `FileHandle.Stat`（fstat）與 `LocalFS.StatIdentity`（跟隨 symlink 的路徑 stat）回同一個可用 `==` 比對的 `FileStat`。Windows 的 `Instance.Known` 為 false、`Ctime` 為零值；`Instance.Known` 為 false 時不得快取、不得當成同一個檔案。
- `LocalFS.OpenFollow` 跟隨 symlink、接受硬連結，只拒非一般檔；`promptcache` 的 rollout 讀取用它，對齊 Rust `prompt_cache::read_new` 的 `File::open`。rollout 掃描等 Rust 用 `open_regular` 的地方才用 `OpenRegular`。Windows 的 `OpenFollow` 可用。
- `StdioSpawner`（正式 `hostexec.Stdio`，只在本機；fake `FakeStdioSpawner` 依寫入次序重放 `StdioScript`）：逾時一律用 `ctx`；讀逾時不丟資料，寫失敗後該行程不可再寫；子行程結束後 `ReadLine` 回 `io.EOF`；`Close` 殺整個 process group；stderr 丟棄；單行上限 32 MiB。

### 持鎖契約與鎖序（P3-0c 定案，依 Rust 實際路徑）

- **`SupervisorTurnOps.StartBotLockedWith(ctx, guard, opts)` 與 `StopBotLockedIfIdle(ctx, guard)`** 要求呼叫端先向同一顆 `BotLock` 取得 `BotLockGuard` 並傳入；方法內部絕不再對同一 `guard.BotID()` 呼叫 `LockBot`（否則死鎖）。入口驗證 `guard != nil && guard.Held()`，未持鎖回 `PortInvalidInput`。
- **`StartBot` / `StopBot` / `Prompt*`**：由被呼叫端自行取得並釋放 bot 鎖；呼叫端不得在已持該 bot 鎖時呼叫非 `*Locked*` 方法。

#### 鎖的層級（由外到內，只能往內取）

1. `FORK_LOCK`（`daemon/src/fork.rs:71`，Go：`State.ForkLock`）：fork 序列化，最外層。
2. `default_sync_lock`（`crates/am-lifecycle/src/default_session.rs:40`，Go：`State.DefaultSync`）：預設 session 同步，內部會取 bot 鎖（`default_session.rs:94`）。
3. bot 鎖（`BotLocks`，每 bot 一把；多顆時一律走 `LockBotsInOrder`）。
4. config 投影鎖 `PROJECTION`（`daemon/src/projection.rs:30`）。
5. DB 寫入交易（`db::begin_write`，即 `BEGIN IMMEDIATE`）。

已查的實際路徑都符合上述順序：
- fork：`fork.rs:89` 取 `FORK_LOCK` → `fork.rs:174` 取目標 bot 鎖 → `fork.rs:181` `update_and_project`（`PROJECTION`）→ DB。
- `recheck_status`（`daemon/src/api.rs:6080`）：bot 鎖（阻塞取）→ `begin_write`。
- hook spool：bot 鎖 → spool 目錄 `flock`（只包住 `hook-spool.jsonl` 改名成 `.claim`）→ 放掉 → bot 鎖內併檔、逐行 `hookinbox.Accept`（每行一筆 DB 寫入交易）→ 刪 `.replaying`。hook 子行程只拿目錄 `flock`、從不拿 bot 鎖，所以沒有環。
- 遠端 spool：bot 鎖整段握住 claim（ssh）→ 逐行入庫 → ack（ssh）→ statusLine 交 `process_locked`；任何一步失敗都不 ack。定時掃描與合併觸發用 `TryLockBot`，順序是先試鎖、再過閘門；閘門表與卡住計數是葉節點鎖。
- `FORK_LOCK` 與 `default_sync_lock` 之間目前沒有互相取用的路徑（已查 `fork.rs`、`default_session.rs`），兩者都在 bot 鎖之外。

同一份行為規格由 `portstest.RunBotLockConformance` 驗證，`FakeBotLock` 與 `appstate.BotLocks` 都跑同一組測試（排序去重、失敗放鎖、ctx 取消、TryLock）。排序與去重在 `ports.AcquireBotLocksInOrder` 實作一次，兩邊共用。

#### 主機 authority gate（`internal/hostauth`）

每條連線一把 `sync.RWMutex`。`RunIfCurrent` 取讀側，`Apply`／`Remove`／`Reconnect` 取寫側。持 bot 鎖時可以取 gate；持 gate 時不得取 bot 鎖，也不得在 `BEGIN IMMEDIATE` 交易內等 gate。`Manager` 的表鎖是葉節點：持有時不做 I/O、不呼叫 hook（`Hooks.Replaced`／`Removed` 在兩把鎖都放開後呼叫）。

`Manager` 只管權威：ssh master、ping 監督、`connected` 狀態與 `SessionForBot`／`SessionForRun`／`IsConnected` 屬接線單。接線時以 `Manager.Resolve`／`LocalGeneration` 組 `hostexec.Config`，再用 `SetExec` 交回。

#### 葉節點鎖

`BotLocks` 的表鎖、`TimerGens`、`Startup`、`Background` 的表鎖，以及之後接入的 `Mutex<HashMap>` 類行程內表，都是葉節點：持有期間不取任何其他鎖、不做 I/O、不 await。

#### 規則

- **允許**：bot 鎖期間做 herdr／主機 I/O 與 `EventSink.Emit`、`TurnEvents.Publish`。Rust 靠這把鎖把同一 bot 的送字排成一列（`start_bot_locked_with` 在鎖內 `agent_start`；`try_fallback` 與 `capture_hookless_turn_locked` 在鎖內讀畫面；`slash`、`prompt`、`composer_draft` 的 `_locked` 路徑在鎖內送字）。Go 移植時不得把這些 I/O 移到鎖外，否則同一 bot 的操作會交錯。
- **禁止 1**：`BEGIN IMMEDIATE` 交易內做任何 I/O，或在交易內等 bot 鎖。
- **禁止 2**：持有葉節點鎖時做 I/O，或取其他鎖。
- **禁止 3**：持 bot 鎖時呼叫非 `*Locked*` 入口（會再取同一把鎖）。
- **禁止 4**：反向取鎖（內層持有時取外層）。
- **所有 `Unlock` 與 tx rollback 一律 `defer`**：Rust 的 guard 在 panic 時會自動釋放；Go 的 `recover` 之後，沒有 defer 的鎖會永遠卡住。
- **多顆 bot 鎖只能經 `LockBotsInOrder(ctx, ids)`**：依 `BotID` 排序去重後逐顆取，中途取消（ctx）會放掉已取得的鎖。持有 bot 鎖時不得另外呼叫 `LockBot` 取其他 bot。
- **`TryLockBot`**：忙就跳過，不等。Rust 對應：`daemon/src/runners/remote_trash.rs:93`（`try_lock_owned`，跳過該顆）、`:212`（每顆先 try、鎖內重讀、鎖握到清完）、`runners/remote_purge.rs:37`。

#### 多顆 bot 鎖的 Rust 路徑（Go 移植時照這些路徑用 `LockBotsInOrder`）

- `api.rs:3983` `lock_bots_in_order`（排序去重後依序 `bot_lock().lock_owned()`）。呼叫端：`delete_project`（`api.rs:2395`）、`delete_bot`（`api.rs:3859`）、`restore_bot`（`api.rs:4074`）、`delete_intents.rs:170,214`（經 `runners/app_ports_p11.rs` 包裝）、`project_relocate.rs:158`。
- `schedules/api.rs:225–237`：`BTreeSet` 排序後依序取鎖，之後開 `begin_write` 交易（鎖序正確，交易在鎖內）。

#### 父子兩顆 bot 鎖的 Rust 路徑（不會在持鎖時取第二顆）

- `reconcile.rs:1044`：認領子 agent 時持有 **parent** 的鎖；從該處起到函式結束，沒有再取其他 bot 鎖。
- `promote_intents.rs:164`：持有 **child** 的鎖；同一檔案內沒有再取其他 bot 鎖。

### 背景任務（`Background`，對照 `TaskTracker`＋`background_loop.rs`）

- **`Go(ctx, name, fn)`**：任務的 ctx 由「關機」與呼叫端的 `ctx` 共同取消。HTTP handler 要讓任務脫離請求存活時，傳 `context.WithoutCancel(ctx)`（對應 Rust `detach`）。
- **任務 panic**：`recover` 後以 `name` 與 `debug.Stack()` 記 log，不重新 panic；行程存活、其他任務照跑、`Wait` 照常返回。
- **常駐迴圈用 `SpawnRestartable(name, factory)`**：panic 後依 1、2、5、15、30 秒退避重啟（之後固定 30 秒）；factory 正常返回即結束；關機即停；關機後呼叫不啟動（對應 `spawn_restartable`）。
- **任務內另開的 goroutine 一律走 `Background.Go`**，禁止裸 `go`（`recover` 管不到裸 goroutine）。
- **`Stop()` 之後仍可 `Go`**：任務的 ctx 已取消，應自行結束；`Wait` 會等它們。
- **關機**：`Stop()` 後以 `WaitFor(30s)` 等待，逾時回傳仍未結束的任務名（對應 `SHUTDOWN_GRACE` 與 #1463）。Go 無法強制中止 goroutine，逾時只記名單，不 abort。
- **shortcut**：Rust 逾時會 abort 任務；Go 不強制中止，超時後的等待 goroutine 要等任務自行結束才會退出。

### 行程內狀態容器（P3-0c，`internal/appstate`）

| Rust 來源 | Go `internal/appstate` | 語意 |
|---|---|---|
| `App::bot_lock`＋`retain_bot_locks`（`daemon/src/state.rs`） | `BotLocks`（實作 `ports.BotLock`）：`LockBot`、`TryLockBot`、`LockBotsInOrder`、`Retain` | 每 bot 一格 1-slot 信號量；格的參考數＝持有＋等待；`Unlock` 冪等 |
| `App::background_tasks`（`TaskTracker`）＋`App::shutdown`（`CancellationToken`） | `Background`：`Go`、`SpawnRestartable`、`Wait`、`WaitFor`、`Unfinished`、`Stop`、`Shutdown` | 以 mutex＋名字表計數，`Go` 與 `Wait` 並行安全；`Stop` 後仍計數 |
| `App::boot_id`（`db::ulid()`） | `State.BootID()`（空字串時 `db.NewULID()`） | 行程啟動一次，測試可注入固定值 |
| `App::startup_ready`＋`startup_ready_watch` | `Startup`：`IsReady`、`SetReady`、`WaitReady(ctx)` | 預設就緒（與 `AtomicBool::new(true)` 相同）；未就緒時 `WaitReady` 阻塞到 `SetReady(true)` |
| `App::fallback_timers`、`App::stall_timers`（`run_id -> generation`） | `TimerGens`：`Arm`、`IsCurrent`、`Current`、`Cancel`、`Finish`、`Set`（測試用） | `Arm` 覆蓋舊世代；`Finish` 只在世代仍相符時刪除，舊 timer 收尾不會刪掉新 timer |
| `static FORK_LOCK`（`daemon/src/fork.rs:71`） | `State.ForkLock`（`*Mutex`，`New` 內初始化） | 外層鎖，見上方鎖層級第 1 層 |
| `App::default_sync_lock` | `State.DefaultSync`（`Mutex`：`Lock(ctx)`、`TryLock`、`Unlock`） | 外層鎖，見上方鎖層級第 2 層 |

- `State` 聚合上述元件，實作 `ports.BgTasks` 與 `ports.ModeMarker`（`ModeLive`）。
- 各 timer 表的世代計數器是每張表自己的（Rust 是各呼叫點的 `static AtomicU64`）；世代只在同一張表內比較，語意不變。
- 清冊中屬於行程內表的項目，本單只實作上表所列；其餘依下方清冊各自標到使用它的單號。

### 刻意延後之領域介面清冊（完整盤點 `am-lifecycle` 與 `am-supervisor` 全部 `pub trait`）

下列 Rust trait 刻意不在 P3-0a 預先定義空殼，待對應單實作時依 `RuntimeSet` 擴充規則補入（純聚合 supertrait `LcHost`、`StartContext`、`*Context`、`agy_images_collect::Host`、`RestartKindFixture`、`HookHost` 在 Go 以 `RuntimeSet` 取代，不再另建聚合介面）：

| Rust 來源 trait | 延後歸屬單 | 理由 |
|---|---|---|
| `am_base::capabilities::Cfg`（寫入層 `ConfigStore` mtime 409） | **P3-5a**（`internal/config/store`） | 唯讀已由 `ConfigReader` 覆蓋，寫入層隨設定儲存單定案 |
| `lifecycle::poller::{ProgressPollers, ProgressEmitted}` | **P3-2p**（`lifecycle/poller`） | 進度輪詢與每 run 的節流時間戳，與 `StallTimers`／`FallbackTimers` 同屬 poller 狀態機，由 poller 單一起接入；鎖為葉節點 |
| `default_session::DefaultSessionProjection`、`background_jobs::JobCounts` | 已於 **P3-2g** 實作（`internal/lifecycle/lcaux`） | `DefaultSessionProjection` 與 `JobCounts`（`BackgroundCounts`）隨 `lcaux` 落位；`DefaultSyncLock` 已於 P3-0c 實作（`State.DefaultSync`） |
| `tui_prompts::SurveyFingerprints` | **P3-2a**（`tui_prompts`） | 問卷指紋的值型別與比對規則屬 `tui_prompts`，與選單指紋辨識一起移植 |
| `hookrecv::{SpoolFoldStuck, ClassifyFailures}` | **P3-4h**（`runners/events`、`hookrecv`） | hook 收件匣計數依附 hookrecv 的 worker 生命週期，需同單定案；`events::PaneWatchers` 已於 P3-2i 實作（`messages.PaneWatches`） |
| `supervisor::role_faults::RoleFaultTable` | **P3-3b**（`supervisor/policy`） | 角色故障的值型別（`RoleFault`）屬 policy 規則層，故障表的讀寫規則隨它一起定案 |
| `supervisor::watchdog::WatchdogDeadlines` | **P3-3c**（`supervisor/health`） | 單調截止時間與 watchdog 判定同屬健康探針，截止時間的計算由 health 單定案 |
| `lifecycle::s6_ports::ScreenServices` | **P3-2c**（`screen`） | 畫面清理與回音剝離輔助介面 |
| `codex_history::{HistoryConn, HistorySource, CodexHistoryHost, CodexHistoryState}` | **P3-2d**（`codexrollout`） | Codex 結構化歷史證據讀取 |
| `lifecycle::s6_ports::{GrokTranscriptServices, TranscriptOriginServices}` | **P3-2e**（`transcript`） | 底層讀取已由 `TranscriptAccess` 覆蓋，匯入語意歸 `transcript` 單 |
| `lifecycle::s6_ports::{StartServices, SetupShareServices, IdentityAccess}`、`session_ports::{HandoffSessionRepo, ShareSessionRepo, RestartIntentRepo, PaneWatchPort, RemoteCleanupPort, PreviewPort, SessionProviderPort, ShimInstallPort}` | **P3-2f**（`setup`）＋ **P3-2m**（`start`） | 啟動與受限環境組裝細節隨 `start`/`setup` 定案 |
| `judge::{JudgeFuse, ask_option::PendingQuestion, report::ReportNotifier, stuck::StuckPaneReader}` | **P3-2h**（`judge`） | 上游 LLM 已由 `JudgeLLM` 覆蓋，限流保險絲與通知歸 `judge` 單 |
| `lifecycle::s6_ports::{TurnEventHostServices, TurnErrorServices, TurnErrorQuotaAccess, RunStateServices}` | **P3-2i**（`messages`）＋ **P3-2b**（`classify`） | turn 事件與錯誤分類內部服務 |
| `lifecycle::s6_ports::{QueueServices, QuotaHoldServices, OwedDeliveryServices, SuggestionServices, BusySendServices}` | **P3-2j**（`queue`＋`quota_hold`） | 佇列、額度暫停與欠發送收尾服務 |
| `send_ports::{IdleSleepPort, SupervisorSendRepo, HandoffSendRepo, ShareSendRepo, AttachSendPort, AttachTxPort, AttachConnPort, PaneWatchPort, CodexSendPort, SendEnvPort}`、`s6_ports::{CodexSteerServices, SendNowServices, ResumeNudgeServices}` | **P3-2k**–**P3-2l**（`delivery`/`prompt`） | `MaintenancePort` 已於 P3-0a 完成，其餘送字子介面隨 `delivery`/`prompt` 補齊 |
| `lifecycle::s6_ports::{StopServices, InterruptionServices, InterruptGraceHostServices, RestartHoldHostServices}` | **P3-2n**（`stop`＋`interruption`） | 優雅停止、寬限期與重啟保留服務 |
| `lifecycle::s6_ports::{StuckTurnServices, DeadPanesServices}` | **P3-2p**（`poller`＋`stuck_turns`） | 卡住回合與死 pane 掃描服務 |
| `lifecycle::s6_ports::RelayWatchServices` | **P3-2q**（`live`＋`relay_watch`） | relay 逾時與完成監看服務 |
| `am_supervisor::relay_auth::RelayTokenVerify` | **P3-3e**（`supervisor/responder`） | relay token 驗證介面 |
| `am_lifecycle::lifecycle::api_bot_port::ApiBotPort`（含五組錯誤 enum 與 `ApiNativeStartMode`/`ApiBeginStopResult`/`ApiRunStopProof`） | **P3-4f**（`apibot/runtime`） | 型別緊耦合 `api_bot` 狀態機，避免在 P3-0a 提前失真 |
| `am_lifecycle::ingress_ports::{TurnCommands, TurnConnOps, MessageTxOps, TurnFenceOps, QuotaCommands, SupervisorSignals, SupervisorRepo, BotOpsRepo, HandoffRepo, HandoffConnRepo, BotOpsPort, HostSidePort, ProviderPort, ApiPort, ReconcileCommands, IngressCommands}` | **P3-4n**（`internal/api/core`） | 屬 HTTP ingress 門面命令介面 |
| `login_prompt::LoginNeeded` | **P3-4k**（`runners/quota`） | 屬記憶體登入狀態，隨 quota runner 補入；`models::ModelsCache` 已於 P3-4l-0 移入 `runners/runaux` |

協調者 `ensure_env`／`merge_into_manager_project` 的 config 改寫：`responder.ConfigEnv{Config, Read, Shell}` 實作 `EnvProjector`，`EnsureRoleBotIn`／`MoveBotIn` 照 Rust `ensure_role_bot`／`adopt_into_manager_project` 改 `*config.Config`，丟進 `projection.Service.UpdateAndProject`（#2510）執行；身份查詢走 `tools.IdentitiesForHost`＋`IdentityForHost`（`Shell` 未給時只看 config 與內建身份），路徑走 `config.CanonicalPath`。

## 核心表查詢與寫入層（P3-1i，`internal/db`）

全部寫入走 `CoreStore.Write`（影子寫池，禁區表守門不變），讀取走 `CoreStore.Read`。行為與 Rust 1:1，包含失敗語意：

| Rust 來源 | Go | 備註 |
|---|---|---|
| `db/api_bot.rs`（圍籬、checkpoint、預留／收據、帳本範圍、保留與清除、拒絕回應、卡住偵測） | `apibot.go` | `Checkpoint` 不匯出原文，`String`／`GoString` 都是 `<private>`；checkpoint 與 usage 先正規化（`UseNumber`）再驗 |
| `db/turn_guard.rs` | `turnguard.go` | 合法邊表與 trigger DDL；`turnguard_test.go` 逐對比對 `fresh.sql` 的 trigger |
| `db/predicates.rs` | `predicates.go` | SQL 條件字串與前綴常數，照 Rust |
| `db/update_restart.rs` | `updaterestart.go` | 每句一交易（Rust 為逐句 autocommit）；寫入失敗時前面已寫的列保留 |
| `db/api_bot.rs::iso_in` | `iso.go` `IsoIn` | 超出範圍回現在時間 |

- 卡住偵測的查詢失敗照 Rust 的 `unwrap_or`：存在性查詢視為不成立，session 查詢視為沒有 session，回合狀態視為 None（即已結束）；每次失敗以 `slog.Warn` 記一行。bot 清單的查詢失敗則回傳錯誤（Rust 為 `?`）。
- 未移植：升級遷移測試（屬 `migrate`）、`install_guard`（trigger 已在 `fresh.sql`）。
- 整列讀取（`Fetch`、`ActiveRun`、`LiveBots`、`TurnWithOwner` 等，`strict.go`）的解碼照 sqlx 0.8：文字欄只收儲存類型 TEXT 且內容是合法 UTF-8，`int64`／`bool` 只收 INTEGER，`float64` 只收 REAL；不符就整個讀取回 `ErrColumnDecode`，不轉型、不截斷。NULL 照 sqlx：指標欄是 nil，非指標欄是空字串／0／false（不報錯）。
- Rust 的 struct 沒有、只有 Go 多讀的欄位標 `db:"…,loose"`，維持原本寬鬆的掃描：Rust 不解這些欄位，它們的壞值不能讓 Go 多失敗。之後 Rust 的 struct 有了該欄位就拿掉 `loose`。
- `internal/auth`（principal 解析與授權規則的 bot／project／角色讀取）、`internal/share/**`（分享、budget、portal、svgcheck）、`internal/webpush`（通知內容與已讀覆蓋）、`internal/dbview`（`ScanPane`、`ScanSchedule`、`ScanOccurrence`、`Aliases` 等共用 view）與 `internal/stateview` 自己的 `rows.Scan` 也包進 `db.StrictDests`（下面 `internal/db` 那條的規則）。bot 列解不出來時 principal 解析回 503，同 Rust `db::bot` 的 `Err` 分支；webpush 原本就忽略錯誤的讀取照 Rust `unwrap_or_default` 當成空值。維持寬鬆：`stateview` 的 `columnMaps`（`SELECT *` 掃進 `any` 再轉 JSON，刻意吃任何型別）與 `SELECT 1`／`EXISTS`／`COUNT(*)` 掃進 `int` 的探測（#2559）。
- 型別由驅動交出的值判斷（TEXT 是 `string`、BLOB 是 `[]byte`），SQL 不加 `typeof`，沒有額外的欄位成本。
- `internal/db` 裡對應 Rust `query_scalar`／`query_as`／`row.get` 的純量與少欄讀取也走同一套規則（`StrictDests`）：`scalarString`（`BotHost`、`ShareWorkspace`、`CagedWorkspace`、`EnsureConversationID`）、`BotHandedOffTo`、`ListUpdateRestart`、`receipt.go` 的三個讀取、`apibot.go` 的 session／attempt／保留候選／被拒回應／卡住偵測讀取。`receipt.go` 在 Rust 用 `row.get`，壞值是 panic；Go 回 `ErrColumnDecode`。卡住偵測的 session 讀取解碼失敗照上面的 `unwrap_or` 視為沒有 session。開機補資料 `live_backfill.go`（`bot_reads`、`release_triage` 的掃描）與 `MuseStartRunsToPrune` 也是。其他套件用匯出的 `db.StrictDests` 走同一套規則，`*sql.NullString`／`*sql.NullInt64` 照 `Option` 處理：`runners/reconcile` 的 autostart 改讀 `db.LiveBots`（同 Rust `db::live_bots` 整列解碼，任一列壞掉整輪不啟動），其餘查詢（pane 掃描、child 收養／退休、revive、bulk restart、promote intents）的 `rows.Scan` 都包進 `db.StrictDests`；`internal/supervisor/store` 的整列掃描（`scanStruct`，對應 Rust `FromRow`）與各自的少欄讀取也是。`side.go` 的 pane 指紋是 Go 自己的變化偵測、沒有 Rust 對應，維持寬鬆。
- `internal/api/**` 自己 `rows.Scan`／`QueryRow().Scan` 的讀取（c1／c2／c4／c6／c7、core、lineage、readmarks、projects、ledger、outbox、drafts、botops、peers、panes、miscreads 等，含共用的 `lineage.ScanSession`／`ScanClaim` 與各套件的 `scanRow`／`queryOne`／`fetchOne` 小工具）也包進 `db.StrictDests`；欄位型別照 Rust 對應的 `query_as`／`query_scalar`／`FromRow`／`row.get`。Rust 用 `row.get` 的（如 judge shadow 列表）壞值是 panic，Go 回 `ErrColumnDecode`，handler 照原本的錯誤回應。維持寬鬆的只有不讀儲存欄位的存在／計數探測（`SELECT 1` 掃進 `int`）；`internal/ledger` 的 `ledger.Scan` 已轉嚴格（見下）。
- 其餘套件自己 `rows.Scan`／`QueryRow().Scan` 的讀取也包進 `db.StrictDests`，有 `dest ...any` 的小工具（`scanOne`、`queryOne`、`scanRow`、`queryRow`、`scalar[T]` 等）在裡面包一次，呼叫端跟著變嚴格；欄位型別照 Rust 對應的 `query_as`／`query_scalar`／`FromRow`／`row.get`，Go 自己多出來、沒有 Rust 對應的讀取也一樣嚴格。涵蓋：上面 `internal/api/**`、`internal/auth`、`internal/share/**`、`internal/webpush`、`internal/dbview`、`internal/stateview` 之外，還有 `internal/lifecycle/**`（hook、judge、transcript、觀察、啟停、prompt 送出、poller、live、agy 插入／圖片／忙碌、`queue`）；`internal/apibot/runner`、`runtime` 與 `internal/services/ai/**`；`internal/runners/**`；`internal/supervisor/**`、`internal/supervisorowned` 與 `internal/supervisorinbox`（`ScanAssignment`、`scanFirst`）；`internal/ledger`（`ledger.Scan` 在內）、`schedules`（`scanSchedule`／`scanOccurrence`）、`preview`、`triageledger`、`keepwarm`、`updatewatch`、`goneburst` 的 `Who` 與 `cmd/agents-managerd-go` 的 wire；以及 `intents`、`relay/expectreq`、`relay/expertcluster`、`relaypolicy`、`msgtranslate`、`hookinbox`、`dueactions`、`cacheclock`、`attach`、`attachsweep`、`agycopy`、`bottrash`、`claudesessionwatch`、`eventbus`、`herdrrecovery`、`hostwire`、`projecthooks`、`projectrelocate`、`launchrev`、`upstreamupdate`、`quota`（`cache.go`）、`rewind`（`anchor.go`）、`spawnhints`（#2559）。
  - `StrictDests` 另收 `*sql.NullBool`（同 `Option<bool>`：NULL 時 `Valid` 為 false，其餘只收 INTEGER），給 `apibot/runtime` 的 fresh target 讀 `expiry>?`。
  - `queue` 的排程是否仍有效（`ScheduledTurnAllowedSQL`）照 Rust `query_scalar::<bool>` 讀成布林，不再當文字讀再跟 `"1"` 比；`PendingRetries` 照 Rust `(String, String)` 讀 `bot_id` 與 `next_flush_at`。
  - Rust 用 `row.get` 的讀取（如 judge shadow 列表）壞值是 panic，Go 回 `ErrColumnDecode`，handler 照原本的錯誤回應。逐列掃描的清理與巡檢（apibot sweeper、relay 的 child-done／follow-up／deputy）遇到一列解不出來就整輪停下，同 Rust，不跳過壞列。
- 刻意維持寬鬆的讀取（不是漏掉）：
  - 不讀儲存欄位的探測：`SELECT 1`／`EXISTS(...)`／`COUNT(*)` 掃進 Go `int`（`auth`、`api/c4`、`api/readmarks`、`api/ledger` 的 `MessageInProject`、`ledger.exists` 與 `ledger` 的 `queryOne` exists 探測、webpush 的 live bot 計數、`runners/rewind` 的 `scalarInt`、`projection` 的 `recentlyRemovedBots`）。值是 SQLite 算出來的 INTEGER，嚴格解碼不會改變結果。
  - 依欄名動態讀取、掃進 `any`、本來就吃任何型別的通用讀取：`stateview` 的 `columnMaps`（`SELECT *` 轉 JSON map）、`lifecycle/start` 的 `accept.go`／`flow.go`（每欄掃進 `*any` 再依欄名挑 `id`）、`supervisor/maint` `failover.go` 的 `queryMaps`、`apibot/turncost`（每欄掃進 `any` 再自己照 sqlx 檢查型別）、`runners/shellidentity` `botReference` 除了 `id`／`kind`／`identity` 以外的欄位。
  - 自己檢查型別的讀取：`goneburst` 的 `Spans` 每欄旁邊一起讀 `typeof(...)`，不是 TEXT 就自己報錯。
  - `lifecycle/livedebt` 的 `Recover`（`SELECT run_id FROM live_apply_debts UNION ...`）：NULL `run_id` 要讓整份列舉報錯、不排任何重試；`StrictDests` 照 sqlx 會把 NULL 讀成空字串（Rust `query_scalar::<_, String>` 會為空字串排一次重試），Go 現在的做法比較安全，所以留著。
  - 刻意讀位元組或結構的：`services/ai/voice` `Lookup` 的指紋是 BLOB（`[]byte`）；`runners/reconcile` `side.go` 的 pane 指紋；`internal/shadow` 整包（整庫比對與初值傾印，`CAST(col AS TEXT)`、`sqlite_master`、`PRAGMA table_info`，不能因為怪列失敗）；`PRAGMA user_version`（`db/live_prepare.go`、`db/watched.go`、`schemaguard`）與 `schemaguard` 其他的 schema 檢查（`PRAGMA foreign_key_check`、`sqlite_master`、`table_info`）。
  - `db:"…,loose"` 標的欄位（上面那條）。
- 還沒轉、仍是寬鬆的讀取：`projection` 的 `openPendingWrite`（`pending.go` 的 `rows.Scan(&id, &payload)`，payload 是 JSON 字串、解不出來時照原本邏輯當沒有寫入）。

## 共用 kind 清單（`internal/kinds`）

`ClaudeAPI`、`OpenAIAPI`、`APISQLList`（SQL 的 `IN` 清單）、`IsAPI`。`cacheclock` 與 `db` 共用同一份常數。

## `serde_json` 位元組一致編解碼（`internal/serdejson`）

凡需與 Rust `serde_json`（預設未開 `preserve_order` 與 `float_roundtrip`）保持位元組一致的持久化 JSON、雜湊輸入或結構反序列化，一律使用 `internal/serdejson`（不直接呼叫標準庫 `encoding/json`）：

- **序列化入口分工**：
  - `Marshal`／`MarshalString`／`MarshalPretty`／`MarshalPrettyString`：struct 保留**欄位宣告順序**（對應 Rust `serde_json::to_string(&s)`／`to_string_pretty(&s)`），map 依 UTF-8 字典序排序（對應 `BTreeMap`／`serde_json::Map`）。
  - `MarshalSorted`／`MarshalSortedString`／`MarshalPrettySorted`／`MarshalPrettySortedString`／`Normalize`：包含 struct 在內所有物件鍵一律排序（對應 Rust `serde_json::to_value(&s)` 再 `to_string`／`to_string_pretty`），適用於 DB canonical 比較（如 `db/apibot.go` 的 `encodeCanonical`）。
- **解碼入口與嚴格規則**：
  - `Unmarshal`／`UnmarshalString`／`DecodeAny` 與 `UnmarshalWithOptions`／`UnmarshalStringWithOptions`（`UnmarshalOptions{DenyUnknownFields, DefaultMissingFields}` 分別對應 `#[serde(deny_unknown_fields)]` 與 struct 層級 `#[serde(default)]`；單欄位預設值寫 `serde:"default"` tag）。
  - 拒絕尾端垃圾、非法 UTF-8、孤立 UTF-16 surrogate、超過 127 層（第 128 層起）巢狀結構、溢位數字（如 `1e400`）；解碼到 struct 時鍵名**大小寫精確比對**、已知欄位重複報錯、無 `serde:"default"` 且非指標的必填欄位缺席報錯。
  - 型別化解碼對 `null` 嚴格對齊 `serde`：非指標純量、`struct`、`array`、`slice`、`map` 遇 `null` 一律報錯（僅指標 `*T`、`any`、`json.RawMessage` 接受 `null`）；固定長度陣列 `[N]T` 元素個數不符報錯；`-0` 解到整數報錯。
  - 浮點解析對齊 `serde_json` 預設的 `u64` 尾數乘除 10 冪演算法；輸出時 `f32` 在指數 `-6..=12`、`f64` 在 `-5..=15` 使用固定小數點記法；`[]byte` 輸出／解碼為數字陣列 `[1,2]`（對應 `Vec<u8>`）。
  - 已知反方向差異：Rust `serde` 允許用 JSON 陣列（tuple 形式）反序列化 struct，Go 端拒絕（實務上不使用）。
- **struct 撰寫守則**：
  - 每個序列化欄位都必須寫明確的 `json:"..."` tag，否則鍵名會成為 Go 的 `PascalCase`。
  - nil slice／map 會輸出 `null`（Rust 的 `Vec`／`HashMap` 是 `[]`／`{}`）；非 `Option` 集合在序列化前須初始化為空切片／空 map，對應 Rust `Option<T>` 才使用指標。
  - `omitempty` 只用來對應 Rust 的 `#[serde(skip_serializing_if = "...")]`；沒有該屬性的欄位誤加 `omitempty` 會吃掉 `0`、`false`、`""`。`Option<T>` 搭配 `skip_serializing_if = "Option::is_none"` 時用指標加 `omitempty`。
  - 不要使用 `,string` tag 模擬 Rust 字串化；`time.Time` 格式與 Rust 不同，序列化前一律先格式化成目標字串（如 `db.IsoIn`／RFC3339）。

## P3 主力保溫（P3-1c，`internal/keepwarm`）

本單只有元件，**沒有接任何路由或巡邏**。對照 `am_base::primary_keep_warm` 與 `daemon/src/runners/primary_keep_warm.rs`（`Runner`）。

- `Windows` 實作 `cacheclock.KeepWarmWindows`；`cacheclock.Clock.RetainRuns` 連帶清視窗。視窗計時用 `ports.Clock` 的單調時間，DB 時間戳用 `Clock.Now`。
- `Windows` 的鎖是葉節點。`Sweep` 只在 bot 與 bot 之間看關機，已開始的送字與收據寫入不中斷。
- 讀取走 `db`（active run、回合）、`cacheclock.LastTurnForBot`、`runtimepolicy.EffectiveRuntime`；prompt cache 讀數取自 `Deps.Ledger.PromptCache()`。組裝端只需給 port、`Windows` 與同一個 `cacheclock.Clock`。
- 啟動時呼叫 `Service.RearmWindows`；送 prompt 入口呼叫 `Service.NotePrompt`；`POST /api/bots/{id}/keep-warm/skip` 接 `Service.SkipRoute`。
- 已知差異：時間戳的閏秒按展平後的時刻計算（daemon 寫的時間戳不會有閏秒）。

## P3 訊息落地與 turn 事件（P3-2i，`internal/lifecycle/messages`）

本單只有元件，**沒有接任何路由或 herdr worker**。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `lifecycle::messages::{insert_message, insert_message_full}` | `Service.Insert(ctx, NewMessage)` | 同一個 `BEGIN IMMEDIATE` 交易讀 owner 與寫入，commit 後推 `message_added` |
| `insert_message_tx`、`insert_message_relayed_tx` | `InsertTx(ctx, q, NewMessage)` | 不推事件，呼叫端 commit 後呼叫 `Service.EmitMessageAdded` |
| `mark_relay_turn`、`insert_message_idempotent` | `MarkRelayTurn`、`Service.InsertIdempotent` | 重複的 id 回既有那一列、不推事件 |
| `emit_turn`＋`schedule_turn_event_retry`／`clear_turn_event_retry` | `Service.EmitTurn`（`Service.TurnChanged` 接 `eventbus.Turns.Changed`） | 讀 owner 失敗按 2、5、15、30、60 秒重試（`ports.Clock`），每個 turn 只掛一個 timer；呼叫端的 ctx 取消不影響 |
| `db::{Turn, MessageWire}` 的序列化 | `WireTurn`、`WireMessage` | `TestWireShapesMatchTheRustStructs` 比對 `db.rs` 的欄位 |
| `events::{herdr_subscribe_retry_delay, norm, close_retry_delays, status_replay_delays, DRAIN_BUDGET}` | `HerdrSubscribeRetryDelay`、`NormalizeEventName`、`CloseRetryDelays`、`StatusReplayDelays`、`DrainBudget` | 測試用 `FakeClock` 推進，沒有 Rust 的測試版短延遲 |
| `events::{PaneWatchers, watcher_gens, forget_watcher, unwatch_pane_on_session}` | `PaneWatches.{Register, Watching, Forget, Unwatch}` | 訂閱 handle 是 `cancel func()`；一把葉節點鎖，`cancel` 在鎖外呼叫 |
| `events::{status_seq, pane_status_lock, forget_pane_status_state}` | `PaneWatches.{NextStatusSeq, IsLatestStatus, StatusLock, ForgetStatusState}` | 序號跨 pane 全域遞增；`StatusLock` 不是葉節點（持有期間做 DB I/O） |
| `events::{detection_wants_reconcile, reconcile_and_autostart}` | `DetectionWantsReconcile`、`ReconcileAndAutostart` | `ProbeWorkspaces`、`Reconciler` 由後續單注入 |
| `events::{clean_title, poll_titles, apply_agent_title}` | `CleanTitle`、`Service.PollTitles` | 以 host＋session＋pane_id 找 run |

- 組裝端注入 `Deps.Hooks`（child done、排隊送出、deferred live）：`EmitTurn` 常在持有 bot 鎖時被呼叫，三個方法只能排程後立即返回，不得在呼叫端的 goroutine 取 bot 鎖。
- `EmitTurn` 與 `Insert` 不得在 `CoreStore.Write` 的 callback 裡呼叫。
- 重試表是每個 `Service` 一份；整個行程只建一個 `Service`。

## P3 畫面判斷地基（P3-2a 前置，`internal/claudemode`、`internal/capture/claude`、`internal/agyscreen`、`internal/codexupdate`、`internal/lifecycle/live`）

| Rust 來源 | Go | 語意與轉譯範圍 |
|---|---|---|
| `am-base/src/claude_mode.rs::is_mode_row` | `internal/claudemode.IsModeRow` | 權限模式列判斷，全 daemon 只認這一份。`ASCII` 小寫（與 Rust `to_ascii_lowercase` 相同）。測試：`claude_mode.daemon-tests-tests.rs` 唯一一則，以及 `capture/claude.daemon-tests-loose_noise_tests.rs` 中只呼叫 `is_mode_row` 的那一則（`the_one_mode_row_check_covers_all_four_modes_and_not_a_paused_reply`） |
| `am-base/src/capture/claude.rs::NOTICE_MARK`（`'∷'`） | `internal/capture/claude.NoticeMark` | 只有常數；`capture` 其餘部分留給 capture 單 |
| `am-base/src/agy_screen.rs`：`is_rule`、`is_spinner`、`is_timer_row`、`is_duration`、`steps_progress`、`is_progress_line`、`is_numbered_step`、`is_status_row`、`is_busy_marker`、`status_block_start`、`status_block_range` | `internal/agyscreen`（`IsProgressLine`、`StatusBlockStart`、`StatusBlockRange`） | agy 1.5.16 尾端進度區（#2196）。`blocking_dialog`＋`AgyDialog` 的 `reason`／`label` 在 `agyscreen.BlockingDialog`／`Dialog`（`dialog.go`），測試還沒轉譯。轉譯測試：`status_block_covers_only_the_run_above_the_composer`；另加 `StatusBlockRange` 的直接斷言 |
| `am-base/src/codex_update.rs`：`body`、`lower`、`press_enter_footer_lines`、`update_menu_open` | `internal/codexupdate.UpdateMenuOpen`（私有：`body`、`pressEnterFooterLines`） | codex 啟動更新選單是否擋在輸入列前。轉譯測試：`a_wrapped_press_enter_footer…`、`only_a_menu_that_is_blocking…`、`a_scrolled_update_menu…`、`an_older_quoted_update_menu…`。`parse_prompt`、`decide`、執行版本記憶等其餘部分留給 codex 更新單 |
| `am-lifecycle/src/codex_live.rs::rate_limit_switch_prompt_open`（與私有 `rate_limit_footer_open`） | `internal/lifecycle/live.RateLimitSwitchPromptOpen`（私有：`rateLimitFooterOpen`） | codex 額度切換選單的純畫面判斷，依 P3-2q 的 `live` 套件沿用。轉譯測試：`a_wrapped_rate_limit_footer…`、`codex_0157_rate_limit_switch_prompt…`（含引文反例）；`rateLimitFooterOpen` 另加邊界測試。`safety_recourse_picker_open` 與 `picker_open` 不在此單 |

所有讀 Rust fixtures 的測試都以相對路徑讀 `crates/am-lifecycle/src/lifecycle/fixtures/*`，`scripts/ci-rules.tsv` 該列已加 `go`，改 fixture 會觸發 Go CI。
## P3 對話檔讀取與匯入（P3-2e，`internal/lifecycle/transcript`）

- 範圍：`grok_transcript`、`agy_session`、`claude_child_log` 的讀取、解析與匯入（`sync_locked` 三支分支、`import`、`settle_in_flight`）。讀檔走 `ports.LocalFS`（本機）與 `HostExecPort`（遠端）；大小上限 8 MiB。
- 入口：`Env.Sync(ctx, runID)`（對應 `sync_locked`）、`Env.SettleInFlight(ctx, bot, run, turn) (answer, known bool)`（對應 `settle_in_flight`；`known=false`＝Rust 的 `None`，呼叫端照舊看畫面）。
- 組裝端介面 `transcript.Host`（每個方法的 Rust 來源與實際行為）：
  - `MessageAdded`／`TurnUpdated`：對應 `emit_message_added`／`emit_turn`；只在交易提交後呼叫。
  - `ConsumeResume(bot, run, sid)`：對應 `consume_resume_session`（grok 與 agy 在綁定後呼叫；claude 不呼叫）。
  - `SiteFor(bot, run)`：對應 `agy_session::Site::of`（依 host 與 identity 決定讀檔位置；查不到＝不收）。grok 在 Go 也經這裡取得 Site，Rust 的 grok 讀取不經 `Site::of`，這是 Go 版多的一道閘，查不到就不讀。
  - `GrokHome(bot)`：對應 `grok_home_for`；`AgyHome(bot, run)`：對應 `TranscriptRoots::agy_home`（`agy_home_from`）；`ClaudeRoots(bot, run)`：對應 `claude_config_roots`；`HerdrSession(run)`：對應 `claude_herdr_session`。
  - `PanePIDs(run)`：對應 `memproc::dump`＋`pids_in_pane`（失敗時 agy 與 grok 都退回已知對話，同 Rust）。
  - `EchoTexts(turnID)`：對應 `poller::turn_echo_texts`（含附件與 reply 的 `attach::delivered_texts`），由組裝端提供，與 `stop`、`stuckturns` 的 `TurnEchoTexts` 同一實作。
  - `RecordRuntime(bot, run, text)`：見下方「未移植：RecordRuntime」。
  - `RecordStatus(bot, run, text)`：見下方「未移植：RecordStatus」。

### 未移植：RecordRuntime（`claude_child_log::record_runtime`）

Rust 行為：`parse_runtime(text)` 取得最後一次 claude 的 model 與 effort。model 規則：與 `runs.runtime_model` 相同（忽略大小寫）或同家族別名時不寫；run 還沒有 runtime_model 時，若 `bot.model` 與它同家族就用 `bot.model` 的寫法，否則用解析到的 id。effort 與 `runs.runtime_effort` 相同就不寫。兩者都不需要寫就結束。`bot.managed_by == "child"` 時先呼叫 `child_runtime::follow`（把切換寫進子 agent 的設定），失敗就記警告、不寫、下一輪重試。最後 `UPDATE runs SET runtime_model = COALESCE(?, runtime_model), runtime_effort = COALESCE(?, runtime_effort) WHERE id = ? AND state IN ('starting','running')`，有列被更新才推 `bot_status`。

Go 現況：`Host.RecordRuntime` 只接線，`ParseClaudeRuntime`、`SameFamilyAlias` 已移植但沒有寫庫端。`child_runtime::follow` 尚未有 Go 版。待辦：移植 `follow` 與上述寫庫規則，移植後由組裝端實作 `RecordRuntime`。

### 未移植：RecordStatus（`agy_session::record_status`）

Rust 行為：先取最後一則 assistant 的時間（`agy_support::last_assistant_at`），呼叫 `cache_clock::record_agy_transcript` 記為保溫活動（失敗只記警告，不算活動）。若 `run.status_json` 已經有 statusLine（`has_statusline`）就到此為止，以 statusLine 為準、不覆蓋。否則用 model（`runs.runtime_model` 或 `bot.model`）、最後一次輸入 token 數（`last_input_tokens`）與 `cfg.agy.context_window_tokens` 組出 `status_json`（`agy_support::status_json`），與現值相同就不寫；有寫才推 `bot_status`。

Go 現況：`Host.RecordStatus` 只接線；`cache_clock` 的 agy 記錄與 `status_json` 尚未移植。待辦：移植 `agy_support::status_json`、`has_statusline`、`last_input_tokens`、`last_assistant_at`（`agy_support`），以及 `cache_clock::record_agy_transcript`，再由組裝端實作。

### 延後（不在本單）

- agy 副本管理：`clone_conversation`、`remove_script`、`sweep_copies`、`retarget`。
- 測試 `read_tail_directory_swap_keeps_the_opened_directory_fd`（fd 交換競態）。
- `golden_record` trace（未移植）。

### 讀檔安全檢查與 Rust 的對應

- 本機與遠端 claude 讀檔都對齊 Rust 實際執行的 `crates/am-lifecycle/src/lifecycle/claude_child_tail.py`（Go 內嵌同一份內容，常數 `claudeTailPy`）。腳本從 `/` 開始逐層以 `O_NOFOLLOW` 開目錄，所以 config dir 本身是 symlink、或路徑上任一層是 symlink 都拒絕；`projects`、`<cwd>` 同樣不收 symlink；檔案必須 `S_ISREG` 且 `nlink == 1`；recorded 路徑必須是 `<root>/projects/<cwd>/<sid>.jsonl`。
- 本機 claude：`localClaudeRoots` 逐層 `Lstat` 確認都是真目錄（等同 `O_NOFOLLOW` 逐層開），`projects` 也必須是真目錄；檔案經 `PathWithinRoots`（以 `<root>/projects` 為根）比對，hardlink 由 `OpenRegular` 的 `nlink > 1` 拒絕。
- 遠端 claude：`claudeRemoteTail` 直接執行 `python3 -I -c <腳本> <sid> <上限> <標記> <recorded> <roots…> 2>/dev/null; :`，輸出格式與 Rust 相同（標記行、路徑行、內容）。`TestRemoteClaudeReads…` 以真 `sh` 與 `python3` 執行，涵蓋 config dir symlink、路徑中間層 symlink、projects symlink、cwd symlink 逃逸（掃描與 recorded）、檔案 symlink、hardlink。
- 根目錄正規化：`normalizeRoots` 先拒絕含 `..` 的根（Rust 腳本也拒絕），再 `path.Clean`，所以 `/cfg`、`/cfg/`、`/cfg/.` 是同一個根（`TestLocalRootWithTrailingSlashIsTheSameRoot`）。
- agy 的遠端 `Site.Tail`：`[ -f ] && [ ! -L ] && find -type f -links 1` 才 `tail -c`，補上 nlink 檢查。Rust 的遠端 agy `site.tail` 只檢查 `-f` 與 `! -L`，沒有 nlink；Go 版因此比 Rust 嚴（hardlink 會讀不到），待審查者確認是否保留。
- 本機 grok `ReadHistory` 與 Rust `read_history` 的 shell 迴圈一樣：依排序走過 `sessions/*/<sid>/chat_history.jsonl`，第一個一般檔就停（不是 symlink 才算）。本機比 Rust 嚴的兩點（`TestLocalGrokHistoryRefusesWhatTheRustShellReads`）：
  1. 路徑中的 session 目錄是 symlink 時，本機 `OpenRegular` 逐層 `O_NOFOLLOW` 拒絕，回空內容（Rust 的 `-f` 會跟著 symlink 讀到）。
  2. `chat_history.jsonl` 有 hardlink（nlink > 1）時，本機拒讀回空內容（Rust 的 `tail` 會讀）。
  遠端 grok 走 Rust 同一段 shell，沒有這兩點差異。

### 持鎖與 race 點（`Env.Hook`）

- Rust 的 `race_point::hit` 對應 `Env.Hook(point, turnID)`，只在測試設定；組裝端不設即為 no-op。兩個點：`grok_transcript_after_replay_status_read`（綁定分支讀完狀態後）、`grok_transcript_after_reply_read`（匹配分支讀完回覆後）。
- 匯入在 `CoreStore.Write` 的寫入交易內完成，寫入鎖從讀取前就拿著；Go 版的 race 測試以 Hook 啟動另一個 goroutine 寫無關的列，斷言它在匯入結束前不會完成，匯入與回覆都不受影響（`TestAnUnrelatedWriter…` 兩條）。

### 恢復 session 的核對（`ConsumeResume`）

- `transcript.ConsumeResume` 只含 Rust `consume_resume_session` 的 SQL 部分（`resume_outcome` 與 `native_session_id` 的寫入，`latest` `-1` 的跨 bot 判定）。Rust 的副作用（`resumecontext::invalidate`、`ContextLost`、`ScheduleFlushQueued`、`PokeResumeNudge`）由組裝端的 `Host.ConsumeResume` 負責；`hookproc` 目前另有一份相同 SQL 的副本，兩處合併列為待辦。

### 未移植：RecordRuntime（`claude_child_log::record_runtime`）

Rust 行為：`parse_runtime(text)` 取得最後一次 claude 的 model 與 effort。model 規則：與 `runs.runtime_model` 相同（忽略大小寫）或同家族別名時不寫；run 還沒有 runtime_model 時，若 `bot.model` 與它同家族就用 `bot.model` 的寫法，否則用解析到的 id。effort 與 `runs.runtime_effort` 相同就不寫。兩者都不需要寫就結束。`bot.managed_by == "child"` 時先呼叫 `child_runtime::follow`（把切換寫進子 agent 的設定），失敗就記警告、不寫、下一輪重試。最後 `UPDATE runs SET runtime_model = COALESCE(?, runtime_model), runtime_effort = COALESCE(?, runtime_effort) WHERE id = ? AND state IN ('starting','running')`，有列被更新才推 `bot_status`。

Go 現況：`Host.RecordRuntime` 只接線，`ParseClaudeRuntime`、`SameFamilyAlias` 已移植但沒有寫庫端。`child_runtime::follow` 尚未有 Go 版。待辦：移植 `follow` 與上述寫庫規則，移植後由組裝端實作 `RecordRuntime`。

### 未移植：RecordStatus（`agy_session::record_status`）

Rust 行為：先取最後一則 assistant 的時間（`agy_support::last_assistant_at`），呼叫 `cache_clock::record_agy_transcript` 記為保溫活動（失敗只記警告，不算活動）。若 `run.status_json` 已經有 statusLine（`has_statusline`）就到此為止，以 statusLine 為準、不覆蓋。否則用 model（`runs.runtime_model` 或 `bot.model`）、最後一次輸入 token 數（`last_input_tokens`）與 `cfg.agy.context_window_tokens` 組出 `status_json`（`agy_support::status_json`），與現值相同就不寫；有寫才推 `bot_status`。

Go 現況：`Host.RecordStatus` 只接線；`cache_clock` 的 agy 記錄與 `status_json` 尚未移植。待辦：移植 `agy_support::status_json`、`has_statusline`、`last_input_tokens`、`last_assistant_at`（`agy_support`），以及 `cache_clock::record_agy_transcript`，再由組裝端實作。

### 延後（不在本單）

- agy 副本管理：`clone_conversation`、`remove_script`、`sweep_copies`、`retarget`。
- 測試 `read_tail_directory_swap_keeps_the_opened_directory_fd`（fd 交換競態）。
- `golden_record` trace（未移植）。
- 屏幕路徑的 hookless capture（`capture_hookless_turn_locked` 的 startup menu 等）在 `poller.Hookless`；Go 版 transcript 不含畫面擷取，`TestWithoutASessionNothingIsStored` 只驗證沒有 session 時不寫入。

## P3 bot 啟動前置（P3-2f，`internal/lifecycle/setup`）

本單只有元件，**沒有接任何啟動路徑**。注入本文與遠端 `hook.sh` 是 `assets/` 下從 Rust 原始碼機械抽出的內嵌檔，測試每次直接讀 Rust 原始碼逐位元組比對（`setup.rs`、`agent_md.rs`、`kill_guard.rs`）；改 Rust 那邊要一併更新 `assets/` 或常數。

| Rust（`am-lifecycle`） | Go |
|---|---|
| `setup::child_agent_rules`／`agent_name_note`／`child_agent_name_note`／`codex_commit_attribution` | `ChildAgentRules`／`AgentNameNote`／`ChildAgentNameNote`／`CodexCommitAttribution` |
| `persona_text`／`persona_args`／`persona_args_cli_docs`／`herdr_skill_doc` | `PersonaText`／`PersonaArgs`／`PersonaArgsCLIDocs`／`HerdrSkillDoc` |
| `permission_args`／`model_args`／`effort_checked` | `PermissionArgs`／`ModelArgs`／`EffortChecked` |
| `injected_args`／`claude_settings`／`remote_claude_settings` | `Deps.InjectedArgs`／`ClaudeSettings`／`remoteClaudeSettings` |
| `install_remote_hook`／`install_remote_grok_hook`／`install_shim`／`install_herdr_skill` | `Deps.installRemoteHook`／`installRemoteGrokHook`／`InstallShim`／`InstallHerdrSkill` |
| `pane_env`／`pane_env_for_fence`／`pane_identities` | `Deps.PaneEnv`／`PaneEnvForFence`／`identitiesEnv` |
| `agent_md::load`／`push_unreadable_alert`／`compose`／`child_instructions` | `Deps.LoadAgentMD`／`PushUnreadableAlert`／`Compose`／`ChildInstructions` |
| `agent_md::install`／`install_grok_rules`／`install_persona`／`install_agy_persona`／`persona_path` | `Deps.InstallChildInstructions`／`InstallGrokRules`／`InstallPersona`／`InstallAgyPersona`／`PersonaPath` |
| `agent_md::install_codex_profile`（`toml_edit`） | `Deps.InstallCodexProfile`：只改 `developer_instructions` 那個值，字串寫法比對 `testdata/toml_edit_strings.json`（`toml_edit` 0.22.27 產出） |

### 組裝端要提供的介面（`setup.Deps`）

- `FS`＝`ports.LocalFS` 加 `MkdirAll`；`InstallLocalShim` 是函式欄位（兩者的正式實作在 #2434）。遠端 shim 走 `herdrshim.SyncRemote`；`cargo`／`pkill`／`killall` shim 在 #2434 併入前只會記 warn。
- `Hosts`（#2427 的 host authority）、`Config`（已於 P3-0l 改接 `ports.ConfigReader`，讀 `AgentsFresh`、`Snapshot.Codex.StopHook` 與 `Path`）。
- 尚未移植的協作者：`Share`、`Inbox`、`RoleOverlayEnv`、`InterruptHook`、`ModelLister`。
- 暫時各自複製的小函式（有共用套件後搬走）：模型正規化、`expandHome`、shim PATH 前置、`AM_IDENTITIES`、遠端 outbox 路徑、時區偏移標籤。

### 已知差異

- Windows 專用分支未移植。
- `herdr --skill` 走 `ports.HostExecPort`（local fence），不直接起子行程。

## P3 錯誤分類與純判定（P3-2b，`internal/lifecycle/classify`）

本單只有純函式，沒有 I/O、沒有行程內狀態。對照 `am_lifecycle::turn_error`（畫面掃描 `api_error_line`、額度撞限與橫幅桶、重置時長、量表飽和、`is_quota_exhaustion`）、`compaction`（壓縮橫幅解析、Codex 等回覆判定）、`handoff::Footprint`（足跡覆蓋判定）。

| Rust | Go |
|---|---|
| `turn_error::api_error_line` | `classify.APIErrorLine` |
| `turn_error::is_quota_exhaustion` | `classify.IsQuotaExhaustion` |
| `turn_error::is_quota_limit` | `classify.IsQuotaLimit` |
| `turn_error::kind_of` | `classify.KindOf`（`model_at_capacity`／`quota_limit`／`api_error`） |
| `turn_error::banner_bucket` | `classify.BannerBucket` |
| `turn_error::retry_status_row` | `classify.RetryStatusRow` |
| `turn_error::agy_reset_until` | `classify.AgyResetUntil` |
| `turn_error::{is_api_error, is_chrome, codex_json_error, is_model_at_capacity, is_content_blocked(_detail), agy_banner_at, banner_start, banner_shape, usage_limit_banner, exhaustion_line, reset_seconds, limit_bucket, bucket_name, fallback_until, saturate_bucket, is_token_count, …}` | 同一套邏輯，小寫未匯出 |
| `compaction::{carried, from_transcript_tail, note_text, is_screen_notice, codex_waiting_for_reply}` | `classify.Carried`／`FromTranscriptTail`／`NoteText`／`IsScreenNotice`／`CodexWaitingForReply` |
| `handoff::Footprint::{covers_agent, covers_pane}` | `classify.Footprint.CoversAgent`／`CoversPane` |

畫面判斷地基（P3-2b 補齊，供上列使用）：

| Rust | Go |
|---|---|
| `capture::is_activity_shape`（`capture/mod.rs`） | `internal/capture.IsActivityShape` |
| `capture::claude::{is_spinner_glyph, is_noise}`（含 `codex_usage_notice_line`、`is_update_banner`、`is_user_statusline`、`is_agents_md_notice`） | `internal/capture/claude.{IsSpinnerGlyph, IsNoise, CodexUsageNoticeLine}` |
| `lifecycle::screen::{is_noise, is_codex_idle_prompt}` | `internal/lifecycle/screen.{IsNoise, IsCodexIdlePrompt}`（P3-2c `screen` 單在此套件擴充其餘函式） |
| `agy_screen::feedback_survey_span` | `internal/agyscreen.FeedbackSurveySpan` |

- ASCII 小寫一律用 `asciiLower`（對齊 Rust `to_ascii_lowercase`，非 ASCII 原樣保留）；`strings.ToLower` 只在 Rust 用 `to_lowercase` 的地方用。
- JSON 讀取走 `serdejson.DecodeAny`，數字是 `json.Number`，`as_i64`／`as_u64` 只在整數字串時成立（對齊 serde 的 `Value::as_i64`）。
- 時間走 `rstime.ParseRFC3339`／`Time.Compare`／`Time.Add`／`Time.ISOMillis`（對齊 `db::iso_at`）。壓縮橫幅前綴取自 `db.CompactNotePrefixes`；`NOTICE_MARK` 取自 `internal/capture/claude`。
- 畫面測試直接讀 `crates/am-lifecycle/src/lifecycle/fixtures/`（相對路徑，不複製；ci-rules 已對到 go）。
- 已知差異：`AgyResetUntil` 的時長超過約 292 年會在 `time.Duration` 溢位（重置時間實際只有時到天）。

已轉譯的 Rust 測試：`turn_error` 的 mod tests 全數（含畫面 fixture 測試）、`quota_limit_tests` 全數，`compaction` 5 個全數；`capture/claude.daemon-tests-loose_noise_tests.rs` 中只斷言 `is_noise`、`is_mode_row` 的部分（需 `extract_reply`／`activity` 的斷言待 P3-2c 的畫面解析地基）。唯一未轉譯的斷言：`real_limit_banners_are_exhaustions_in_grok_replies_and_hook_details` 內的 `hookrecv::classify_failure`（hookrecv 未移植，P3-2o）。新增 `TestFootprintCoversAgentByPaneTabOrWorkspace`（Rust 無對應測試）。

延後（I/O 或依賴未移植模組，不在本單）：

| 項目 | 歸屬 | 原因 |
|---|---|---|
| `turn_error::{capture, clear, mark_*, record*, owed*}`、`TurnErrorServices`、`TurnErrorQuotaAccess` | **P3-2i** | 寫 DB、quota、行程內欠單，屬 I/O 與狀態 |
| `blocked_reason::{Reason, of, json, observe}` | `internal/lifecycle/blockedreason`（#2564 L7） | 見「blocked 原因、dangerous rm 與問卷巡邏」 |
| `dangerous_rm::{notice, notify_once, observe_screen, …}` | `internal/lifecycle/dangerousrm`（#2564 L7） | 同上 |
| `compaction::{record, codex_screen_note, is_note, is_compact_command}` | **P3-2i** | `record` 與 `codex_screen_note` 寫 DB／經 hook；`is_note`、`is_compact_command` 只給 `record` 用 |
| `handoff::{bot_handed_off_to, project_handed_off_to, refuse, footprint}` | **P3-2i／P3-2f** | 讀寫 DB（`live_projects`、`handed_off_to`） |

## P3 lifecycle 輔助子系統（P3-2g，`internal/lifecycle/lcaux`）

本單只有元件，**沒有接任何路由或背景巡邏**。Go 工具鏈因 Windows 保留裝置名禁止 import path 含 `aux`，因此落位在 `godaemon/internal/lifecycle/lcaux`。沿用 `internal/claudemode.IsModeRow`；所有 DB 寫入走 `db.CoreStore`（影子寫池），JSON 走 `internal/serdejson`，時間走 `internal/rstime`，外部 I/O 走 `internal/ports` 與窄介面。

| Rust 來源 | Go | 備註 |
|---|---|---|
| `am_lifecycle::ask_answers` | `lcaux/ask_answers.go` | `AsksFromTranscript`、`AskFromPostToolUse`、`AskCarried`、`AskFromLocalTranscript`（走 `ports.LocalFS`）、`RecordAskForTurn`、`RecordAskInFlight`；`AskRecord.Content()` 走 `serdejson.MarshalSortedString` |
| `am_lifecycle::child_alerts` | `lcaux/child_alerts.go` | `AlertState`（葉節點鎖取代 process 全域 static）、`QuestionFromScreen`、`AlertableQuestion`（畫面判定以 `AlertScreenClassifier` 小介面注入；`tui_prompts` 已於 P3-2a 移植，生產端接線待 P3-2b）、`FenceFor`、`QuoteLines`、`AlertMessageFor`、`BlockedChildren`、`ParentToTell`、`LastInboundIsOurAlert`、`LastAlertSent`、`KeepTelling` |
| `am_lifecycle::child_done` | `lcaux/child_done.go` | `NearlySameReply`、`NoticeReplyLimit`、`ChildDoneMessageFor*`、`UnsentComposerConflict`、`AttemptOf`、`ChildAlreadyReported`、`RecordUnsentAttempt`、`AlertUndeliverable`（以 `InboxPusher` 窄介面注入）、`SupplementedReplies`、`ClipReply`、`JoinReplies` |
| `am_lifecycle::background_jobs` | `lcaux/background_jobs.go` | `BackgroundCounts`（實作 `JobCounts`，葉節點鎖＋`ports.Clock`）、`ParseBackgroundJobs`、`ServiceShells`、`ListeningPIDs`、`Services`（走 `ports.HerdrPort`＋`ports.HostExecPort`）、`IdentityRecoveryReason`、`RunJSON`（未移植之 overlay 以 `RunOverlayProvider` 介面注入） |
| `runners::background_stuck` | `runners/bgstuck` | `NotifyDue`（`TakeNewlyStuckNow` → 查 run 的 bot → emit bot status → `PromptFromAPIQueueIfBusy` 送 daemon 通知，crid `bg-stuck:<run>:<since>`，文字逐字照 Rust）、`Run`（先等 60 秒再輪詢）。接線 `cmd/agents-managerd-go/wire_bgstuck.go`：restartable loop `background-stuck`，讀 core 唯一 `c.bgCounts`；Orchestrator 呼叫當下讀 `c.lcSend.send`，未接回 `PortUnavailable` |
| `am_lifecycle::default_session` | `lcaux/default_session.go` | `HerdrSessionID`、`SessionAbsent`、`SameWorkdir`、`ValidBotName`、`ImportedName`、`RefuseDefaultSession`、`SyncDefaultSession`（鎖序：`DefaultSync` → `BotLock` → `DefaultSessionProjection` → `CoreStore.Write`） |

- 已知差異：`tui_prompts` 判定已於 P3-2a 移植（生產端接線待 P3-2b）；未移植之 `background_hook`／`agy_waiting`／`blocked_reason`／`prompt_suggestion`／`compacting`／`turn_error` 皆以消費端小介面預留接點，待對應單合入後在組裝層接線。

## P3 judge 純判定（P3-2h，`internal/lifecycle/judge`，部分）

落地撞限判定的完整路徑：遮罩、畫面尾段、閘門、來源標記、占位／結算（`judge_shadow` 經 `CoreStore`）、`observe`、`note_cleared`。`composer_is_idle` 在 `internal/lifecycle/screen`。stuck／report／ask_option／collision／push_worth 與 `[judge]` 設定延後（見下表）。

### Rust → Go 對照（已移植）

| Rust（`am-lifecycle::judge`） | Go | 說明 |
|---|---|---|
| `SUGGESTED_BY`／`SOURCE_LABEL`／`SUGGESTION_ONLY` | `SuggestedBy`／`SourceLabel`／`SuggestionOnly` | 常數 1:1 |
| `badge`、`pct` | `Badge`、`Pct` | 機率四捨五入、0–1 夾回，`math.Round` 與 Rust `round` 同為遠離零 |
| `mark` | `Mark(map[string]any, *float64)` | `Value` 改 `map[string]any`；nil payload 原樣回傳 |
| `Skip`、`gate` | `Skip`（`SkipNone` 為 0）、`Gate(Config, …)` | `Option<Skip>` 改 `SkipNone`；`JudgeCfg` 改地基型別 `judge.Config`（見延後） |
| `request_body` | `RequestBody` | 欄位與題目文字逐字相同；送出時以 `serdejson.MarshalSorted` 排序鍵（serde_json 預設 BTreeMap） |
| `tail` | `Tail` | `str::lines` 改 `lines()`：只剝 `\r\n` 的 `\r`，末行無換行時保留 |
| `mask`、`mask_line`、`split_keep_ws`、`mask_word`、`mask_query`、`query_secret`、`looks_jwt`、`looks_random`、`home_prefix`、`bare`、`wrapping` | 同名（小寫）私有函式 | `to_ascii_lowercase`／`uppercase` 一律 `asciiUpper`，非 ASCII 原樣保留 |
| `KEY_PREFIXES`、`SECRET_NAMES`、`WRAPPERS`、`REDACTED`、`TAIL_LINES`、`TAIL_CHARS` | `keyPrefixes`、`secretNames`、`wrappers`、`Redacted`、`tailLines`、`tailChars` | 常數 1:1 |

### 已轉譯測試（`judge_test.go`，10 個）

| Rust（`daemon/src/lifecycle_tests/judge.rs`） | Go |
|---|---|
| `source_mark_tests::the_badge_names_jev_…` | `TestTheBadgeNamesJevTheProbabilityAndThatItOnlySuggests` |
| `source_mark_tests::mark_adds_the_source_fields_…` | `TestMarkAddsTheSourceFieldsAndKeepsTheRest` |
| `both_switches_must_be_on_and_the_fuse_holds` | `TestBothSwitchesMustBeOnAndTheFuseHolds`（表格，同斷言） |
| `wildcard_projects_include_unlisted_…` | `TestWildcardProjectsIncludeUnlistedProjectsButStillRequireEnabled` |
| `secrets_are_masked_and_layout_is_kept` | `TestSecretsAreMaskedAndLayoutIsKept` |
| `json_shaped_bearer_and_bare_jwts_are_masked` | `TestJSONShapedBearerAndBareJWTsAreMasked` |
| `bare_schemes_query_strings_userinfo_and_jwe_are_masked_too` | `TestBareSchemesQueryStringsUserinfoAndJWEAreMaskedToo` |
| `dotted_words_that_are_not_jwts_survive` | `TestDottedWordsThatAreNotJWTsSurvive` |
| `only_the_tail_of_the_screen_leaves_the_machine` | `TestOnlyTheTailOfTheScreenLeavesTheMachine` |
| `the_request_carries_no_bot_or_project_identity` | `TestTheRequestCarriesNoBotOrProjectIdentity` |

`composer_is_idle` 在 Rust 無獨立單元測試（只在 `delivery.rs` 等處當斷言用），Go 的 `TestComposerIsIdleOnlyWhenTheCursorIsTheWholeInputRow` 是依其定義自寫的案例，不是逐條轉譯。

### 延後（本單不做）

| 項目 | 歸屬 | 原因 |
|---|---|---|
| `reserve_same_work_slot`（collision）、`settle_interrupted`（開機收尾） | P3-2h2／composition | 需寫 `judge_shadow`（表由 Rust `judge::migrate` 建立，Go 目前無此 `db.Record`）。Go 測試要一個 pinned 的 `OpenShadowRW` 夾具，目前 `makeDataDir` 只在 `internal/db` 的 `_test` 內；需要匯出測試夾具或 seam，停下回報 |
| 金鑰讀取與上游 HTTP（`ask`、`ask_noul`、`post_systemone`、`read_key`、`key_status`、`stage_key`、`write_key`） | adapter（另單） | `ports.JudgeLLM` 已改收原始 `[]byte` body、回原始 `[]byte`（見 `ports` commit）；權限 600 檢查與 HTTP 由 adapter 實作。判讀 `answers.is_live_ui.noul`、`model`、`usage.input_tokens` 已在 judge 內完成 |
| `judge::stuck`（`candidates`、`inspect`、`fingerprint`） | **P3-2h2 段一（已移植）** | 見下節「P3-2h2 段一」 |
| `judge::report`、`judge::ask_option`、`judge::push_worth`、sweep 輪轉、`schedule_*` | **P3-2h2 段二（已移植）** | 見下節「P3-2h2 段二」 |
| `judge::collision` 開票路徑（`check_opened`、`opened_candidates`、`repo_projects`、`hint_after_publish`） | **P3-2h2 段二（開票路徑已移植）** | 見下節「P3-2h2 段二」開票路徑 |
| `[judge]` 設定（`JudgeCfg`，`crates/am-config`） | ConfigReader 地基單 | `internal/config` 目前沒有 judge 段；本單的 `judge.Config` 是呼叫端需要的最小欄位（`Enabled`、`Projects`、`MaxPerHour`、`Model`），TOML 接線待定 |
| 設定頁貼金鑰 API 的測試（`a_pasted_key…`、`the_settings_page…`、`a_failed_config_update…`、`a_staged_key…`） | 另單 | 屬 API 與設定寫入層 |

### P3-2h2 段一（stuck＋collision，`internal/lifecycle/judge`）

對照 Rust `judge/stuck.rs` 與 `judge/collision.rs`（派工與認領路徑）。寫入一律經 `db.CoreStore`（shadow），測試用 `testdb.ShadowStore`。

| Rust | Go | 說明 |
|---|---|---|
| `candidates`、`Stuck`、`MAX_CANDIDATES`、`STUCK_AFTER_SECS`、`ALERT_THRESHOLD` | `StuckCandidates`、`Stuck`、`MaxStuckCandidates`、`StuckAfterSecs`、`AlertThreshold` | 候選 SQL 同值；截止時間由呼叫端傳入的 `now` 算 |
| `inspect` | `Service.InspectStuck(ctx, cfg, StuckDeps, Stuck)` | 讀畫面由 `StuckDeps.ReadPane` 提供（回 `ok=false` 即 Rust 的 `herdr_for_run` 回 None）；推通知經 `supervisorinbox.PushInbox` |
| `fingerprint` | `Fingerprint` | FNV-1a 64、`%016x`，與 Rust 位元組相同 |
| `request_body` | `StuckRequestBody` | 問題與 focus 逐字相同 |
| `reserve_slot`（stuck 呼叫） | `Service.reserve`（verdict `stuck_queued`） | 既有的占位路徑，共用同一把 fuse |
| `ClaimAsk`、`check_claim`、`check_assignment`、`check_candidate` | `ClaimAsk`、`Service.CheckClaim`、`Service.CheckAssignment`、`checkCandidate` | 認領的 host fence 由呼叫端以 `ClaimAsk.Fence`（消費端介面 `HostFence`）傳入，不擴大 appstate |
| `reserve_same_work_slot`、`reserve_slot_locked` | `Service.reserveSameWork`、`reserveLocked` | 鎖內重查 `same_work`，再占位；`reserve` 改成拿鎖後呼叫 `reserveLocked`，避免重入 |
| `settle_same_work`、`mark_stale`、`gone` | `settleSameWork`、`markStale`、`gone` | 寫 `jev_same_work`；過時的交辦寫 `$.stale` |
| `push_hint` | `pushHint` | 有 live_bots 時走 `PushInboxIfLive`，fence 內用 `RunCurrent` 包住 |
| `running_cards`、`assignment_card`、`text_card`、`rank`、`overlaps` | 同名（小寫） | `running_cards` 的 bot 迭代改為排序後的 ID（Rust 為 HashMap 順序，不影響名額，因為 `rank` 以 key 作 tie-break） |
| `title_of`、`summarize`、`collapse`、`truncate`、`paths_of`、`issue_numbers`、`digits_at`、`branch_of`、`git_head_branch`、`worktree_dirname` | `collision_text.go` 同名 | 位元組與字元數語意對齊（`paths_of` 的長度以位元組計） |

段二已補上 `schedule_*`（`CollisionSpawner`）與 sweep 輪轉（`Sweeper`），開票路徑見段二。`warn`／`debug` 以 `log/slog` 對應（`hintWarn`、`ObserveReport` 的 run 查詢、`AskContext` 的 debug）。

已知差異：`StuckDeps`／`CollisionDeps` 沒有送鍵方法，「不按鍵」由介面結構保證；狀態轉移測試改用 SQL 直接改狀態（Go 尚無 `assignment_state` 轉移表，釘回頭邊的 `once_out_of_the_startable_states…` 延後）。

對照表與逐條測試：`reports/go-p3-2460-test-mapping.tsv`（52 已轉譯、8 部分、7 延後，延後原因逐條寫在 note 欄）。

### P3-2h2 段二（report、ask_option、push_worth、sweep、schedule，`internal/lifecycle/judge`）

| Rust | Go | 說明 |
|---|---|---|
| `judge::report::observe`、`decide`、`request_body`、`raise` | `Service.ObserveReport`、`DecideReport`、`ReportRequestBody`、`raiseReport` | 通知父 bot 聊天室經 `ReportDeps.InsertSystemMessage`（取代 `ReportNotifier` trait）；推 inbox 經 `supervisorinbox.PushInbox` |
| `judge::push_worth::evaluate`、`should_notify_prob`、`request_body` | `Service.EvaluatePushWorth`、`ShouldNotifyProb`、`PushWorthRequestBody` | fail-open 語意不變：NaN／Inf 一律照推 |
| `judge::ask_option::askable`、`suggest`、`request_body`、`parse_scores`、`outcome`、`lookup` | `Askable`、`Suggest`、`AskRequestBody`、`parseAskAnswer`、`askOutcome`、`Service.LookupAsk` | 題號保留原位置（`q<題號>_<字母>`）；`take(4)` 在過濾之前，與 Rust 一致 |
| `hint_for`、`ask`、`ask_context`、`still_current`、`Fresh` | `Service.HintFor`、`Service.Ask`、`Service.AskContext`、`stillCurrent`、`askFresh` | 背景派發經 `Spawner.Go`；`PendingQuestion` 與 `KeyReady` 由 `AskDeps` 消費端介面提供，不擴大 appstate |
| `IN_FLIGHT`（同一 tool_use 只准一個 task） | `takeFlight` / `releaseFlight`（`sync.Map`） | 與 Rust 的 `Flight` drop 語意相同，以 `defer` 釋放 |
| `runners/judge.rs` 的 `SWEEPING`、`SweepGuard`、`sweep_once` | `Sweeper`（`busy` 旗標、`Round`、`pick`） | 每輪最多 10 筆；已看過的 turn 冷卻 120 秒；`Tick` 經 `Spawner` 丟背景 |
| `schedule_assignment`、`schedule_claim`、`shadow_settled`／`shadow_limit_hit` 的 spawn | `CollisionSpawner.ScheduleAssignment`、`ScheduleClaim`、`ScheduleReport` | 先回來、背景問；取代 `tokio::spawn`，runner 接線待 composition |

已知捷徑：

- `reserveLocked` 之後的 `stillCurrent` 只用 DB 與 `QuestionPending`；送出前的 Rust 測試掛點（`a_background_question_cannot_follow_a_later_turn_before_send`）未移植，送出後的檢查已由 `TestStaleQuestionsNeverPublishAfterTheHTTPGate` 覆蓋。
- `AskContext` 的成功事件以 `deps.Emit` 發 `pending_question_hint`（字面值，與 `AskEvent` 常數一致）。
- sweep 的 panic 釋放由 `defer` 保證，未另寫 panic 測試；關機 join 屬 `appstate.Background`，judge 套件不重測。
- 交辦狀態轉移仍是 SQL 直接改寫（待 `assignmentstate` 合併後改用）。
- 背景派發一律經 `context.WithoutCancel(ctx)`：呼叫端取消（例如 HTTP 斷線）不會中斷已派出的 task，關機由 `appstate.Background` 的根 ctx 負責。Rust 端同樣只看 shutdown，不看呼叫端。
- `HintFor` 不回 error：查詢或讀取失敗記 `slog.Warn` 後當成「沒有建議」，與 Rust `hint_for` 的 `.ok()?` 語意一致。`silentAskGate` 遇錯當 silent。
- `ObserveReport` 的 run 查詢失敗退回 assignment id（記 warn），與 Rust `run_of(...).unwrap_or_else` 一致。
- 結案的前置篩選（`turn_status != completed`、結果 trim 後為空、judge 關閉）在 `CollisionSpawner.ScheduleReport` 做，對應 Rust `shadow_settled` 的前三道 return。

### P3-2h2 段二 開票路徑

`triageledger`（新增 `issue.go`）移植 release-triage 的 `marker`、`defang`、`title`、`render_body`、`source_url_for`、`StoredProposal`（與 `proposals_of`）；`judge/opened.go` 移植 `check_opened`、`opened_candidates`、`repo_projects`、`has_new_issue`，`ScheduleOpened` 對應 `hint_after_publish` 的 spawn。

已知捷徑：

- `repo_projects` 的名單由呼叫端傳入 `projectIDs`（`releasetriage` 讀 `[release_triage] project_ids`）；名單內每個 ID 仍要存在且未刪除。
- `hint_after_publish` 的帳本讀取由呼叫端做：`internal/releasetriage` 在 publish 之後以 `triageledger.Get` 重讀，再交給注入的 `IssueHint`（`triageIssueHint`，與 supervisor 共用同一顆 judge）。
- `source_url_for` 的 URL 常數在 `triageledger` 另寫一份，與 `cmd/releasetriagecheck/sources.go` 同值。

### release-triage 寫入端（#2564、#2544）

| Rust | Go |
| --- | --- |
| `release_triage/ledger.rs` 的寫入與 publish intent | `internal/triageledger/{write,intents}.go` |
| `verdict.rs`、`render_comment` | `internal/triageledger/{verdict,issue}.go` |
| `issue.rs` 的 publish／去重／對帳／preflight／health_probe、`accept_submission` | `internal/releasetriage/{gh,publish,preflight,accept}.go` |
| `release_triage_auto.rs` | `internal/releasetriage/{auto,notice,apimodel}.go`（`RunAutoWithRetry` 給 claude 新版影響分析共用） |
| `POST /api/release-triage/{verdicts,dispatched,auto,publish}` | `internal/api/releasetriage`，群組 `release-triage`，預設關 |

- gh 只經 `GhRunner`；`HostExecGh` 走 `ports.HostExecPort`，`PortMode` 不是 live 時直接回 `PortUnavailable`，不起行程、不寫 intent，也不把錯誤記進 `publish_error`。獨立 shadow 下 `verdicts`、`publish`、`auto` 因 `AnalysisGap()` 直接回 503，不落帳。
- 外部副作用前先寫 publish intent；重試先查遠端標記再決定要不要開票，順序與 Rust 相同。
- `TriageModel` 的正式實作是 `apimodel.go` 的 `APIModel`，由 `wireAIAPI` 指派（見 ai-api）。`build_entries` 與 `rules.toml` 在 `entries.go`、`rules.go`，`release-triage-check` 指令用同一份。
- body 解不開時整個請求轉 Rust，由它回原本的拒絕內容。

已知差異：

- `matched_line` 與 hint 的 JSON 用 `encoding/json` 產生：Go 會把 `<`、`>`、`&` 與 U+2028／U+2029 跳脫成 `\u` 形式，serde_json 原樣輸出。位元組不同、解析後的值相同；帳本與 API 讀端都是解析後比對，不依賴位元組。

### 持久化與 observe（P3-2h，同單後續）

| Rust | Go | 說明 |
|---|---|---|
| `reserve_slot`（`reserve_slot_locked`） | `Service.reserve` | fuse 用 `sync.Mutex`；計數與 INSERT 包在同一個 `CoreStore.Write` 交易內。占位列 `error='pending'` |
| `settle_slot` | `Service.settle` | `db.Patch[ShadowRow]`；失敗也留著、不退還名額 |
| `observe` | `Service.Observe(ctx, Config, Sample)` | 設定由呼叫端傳入（Rust 從 `app.cfg` 讀）；時間走 `ports.Clock`，耗時用 `MonoNow`／`Since` |
| `note_cleared` | `Service.NoteCleared` | Rust 內部 log 後吞掉；Go 回傳 `errors.Join`，由呼叫端決定 log |
| `weekly_limit_line` | `weeklyLimitLine` | 不變 |
| `ask_noul` 的回應判讀 | `parseAnswer` | 原始 bytes 以 `serdejson.DecodeAny` 解開；錯誤字串與 Rust 相同（`no noul in the answer`、`response was not json: …`） |
| `judge_shadow` 表 | `ShadowRow`（`db` tag） | 表由 `schemaguard/fresh.sql` 提供，不在 Go 建表 |

測試夾具：`testdb.ShadowStore(t, seed)`（新匯出，`lcaux`／`messages` 測試已改用）。守門（`formal_path_guard_test.go`）規定：非 `_test.go` 檔不得 import `internal/testdb`，白名單只有 `internal/testdb` 自身。

已轉譯測試（`service_test.go`，對應 `daemon/src/lifecycle_tests/judge.rs`）：

| Rust | Go |
|---|---|
| `concurrent_asks_never_exceed_the_hourly_fuse` | `TestConcurrentAsksNeverExceedTheHourlyFuse` |
| `an_answer_is_recorded_and_later_settled` | `TestAnAnswerIsRecordedAndLaterSettled`（另加 body 鍵序排序斷言） |
| `only_recent_limit_hits_are_settled_by_a_clear` | `TestOnlyRecentLimitHitsAreSettledByAClear`（以 fake clock 取代 `chrono::Utc::now`） |
| `nothing_leaves_the_machine_unless_both_switches_are_on` | `TestNothingLeavesTheMachineUnlessBothSwitchesAreOn` |
| `a_failing_service_is_one_error_row_and_no_retry` | `TestAFailingServiceIsOneErrorRowAndNoRetry` |
| （Rust 無對應）| `TestAnAnswerWithoutANoulIsOneErrorRow` |

未轉譯：`a_pasted_key…`、`a_staged_key…` 等金鑰寫入測試（屬 adapter）；`read_key` 權限測試 `a_key_file_others_can_read_is_refused`（屬 adapter）。
## P3 停止、中斷與中斷寬限（P3-2n，`internal/lifecycle/stop`、`internal/lifecycle/runstate`）

| Rust（`am-lifecycle`） | Go | 備註 |
| --- | --- | --- |
| `run_state.rs` | `lifecycle/runstate`（`Transition`、`Relabel`、`Settler`） | `Transition` 必須在 `Store.Write` 內呼叫 |
| `stop.rs`：`stop_bot*`、`api_begin_stop_transaction`、`interrupt_turn`、`abort_turns*`、`back_to_running`、`finish_stop`、`move_pane_to_own_tab`、`run_alive`、`admit_idle_stop`、`purge_*` | `Service.StopBot*`、`APIBeginStopTransaction`、`InterruptTurn`、`AbortTurns`、`BackToRunning`、`FinishStop`、`MovePaneToOwnTab`、`RunAlive`、`AdmitIdleStop`、`Purger` | `*_locked` 系列收 `ports.BotLockGuard` |
| `interruption.rs` | `Interrupted`、`SendNowInterrupted`、`UnconfirmedSendNow`、`SettleLocked`、`CloseTurn`、`FailInFlight`、`FailInFlightOrOwe`、`Adopt*` | 行程內的帳是 `Service` 欄位（葉鎖），`RetainBots` 清掉已刪的 bot |
| `interrupt_grace.rs` | `NoteUserInterruptOf`、`TerminalInterruptedLocked`、`SettleInterruptEchoLocked`、`EchoVerdict`、`Hold`、`GraceRemaining`、`RememberPrompt` | |

組裝端要提供（`stop.Deps`）：`Queue`（直接給 `*queue.Service`，含 `start_send::withdraw_waiting_tx` 的 `WithdrawWaitingTx`）、`Runtime`（交接拒絕、背景工作數、preview、重啟中、nudge、reconcile）、`TurnSupport`（agy 忙碌與回音、codex 部分回覆、送達紀錄、閒置時間、transcript 路徑信任）、`APIBots`、`Hosts.RunIfCurrent`、`Trash`。正式的 `HerdrPort` 尚未實作，本套件還沒接線。

`RunIfCurrent` 的實作在 `internal/hostauth`（P3-0i），語意照 `HostManager::run_if_current`——整段回呼期間持有該連線 authority gate 的讀側，重設定／重連取寫側。回呼裡會呼叫 `CurrentFence`、`IsConnected`、`HerdrPort`（送 ctrl+c、收在飛回合時讀畫面），這些呼叫**不可以再取同一把 gate**：Go 的 `sync.RWMutex` 在有 writer 等待時巢狀 `RLock` 會死鎖。接線單的 `IsConnected` 與 `HerdrPort` 同樣不得取 gate；回呼裡也不得再呼叫 `RunIfCurrent`、`Apply`、`Remove`、`Reconnect`。

遠端 bot 目錄的回收（`am-base/remote_trash.rs::move_in`）在 `stop/remote_trash.go`：路徑只由遠端家目錄、實例根與通過 `ValidID` 的 bot id 組出，不收呼叫端給的路徑。`restore`／`gc` 尚未移植。

持鎖：公開入口先取 bot 鎖，取到後以 `context.WithoutCancel` 做完「外部動作＋DB」兩半；背景重試取鎖後查 `ctx.Err()` 才寫。`AdoptInterruptedOnRestart`、`SettleLocked`、`TerminalInterruptedLocked`、`SettleInterruptEchoLocked`、`NoteUserInterruptOf` 由呼叫端持鎖。

延後的 Rust 測試（需要尚未移植的模組）：經 `hookrecv::process` 的端到端路徑（P3-2o；本單以 `SettleInterruptEchoLocked` 驗同一判斷）、額度記錄斷言（P3-2o）、`prompt` 路徑（`a_direct_prompt_at_its_insert_state_can_be_interrupted`、`a_lost_interrupt_write_does_not_wedge_the_next_prompt`、`a_tall_draft_is_a_busy_box_with_actions_not_an_unreadable_one`，P3-2l）、child 重啟六條（P3-2m）、`a_stop_left_in_stopping_is_settled_by_the_reconcile_after_a_restart` 與重啟後 `rearm_progress` 的串接（P3-2p）。

## P3 啟動、重啟與等啟動的送出（P3-2m，`internal/lifecycle/start`）

| Rust（`am-lifecycle`） | Go | 備註 |
| --- | --- | --- |
| `start.rs`：純參數（`resume_args_by_kind`、`fork_args_by_kind`、grok `--resume=-1` 判定、`claude_fresh_session_id`、`apply_agy_send_now`、`add_dir_args`…）、角色段落、遠端 stage 腳本 | `args.go`、`roles.go`、`stage.go`（腳本由 `//go:embed` 帶入，守門測試逐字比對 Rust 字面值） | |
| `start.rs`：`context_lost`、`retire_context_lost`、`pending_fork`、`unsettled_fork`、`is_first_contact`、`fork_identity_note`、`native_resume_plan`、`stage_cross_identity_transcript*` | `Service.ContextLost`、`RetireContextLost`、`PendingFork`、`NativeResumePlan`、`IdentityConfigDir` | |
| `start.rs`：`start_bot*`、`start_load_bot`、`start_session`、`start_insert_run`、`start_connect`、`start_fork_and_resume`、`start_pane_and_launch`、`reattach_taken_agent`、`start_finish`、`acquire_run_pane`、`close_pane_and_tab`、`close_tab_if_empty`、`StartPaneGuard` | `Service.StartBot`、`StartBotWith`、`StartBotLockedWith`、`ClosePaneAndTab`、`CloseTabIfEmpty`（其餘為套件內函式） | `agent.start` 重試 10 次、間隔 300+200·n ms，走 `ports.Clock` |
| `start_send.rs`：`Starting`、`note_run_gone`、`withdraw_waiting_tx`、`withdraw_turn*`、`withdrawn_note`、`flush_if_running`、`flush_once_running` | `InProgress`、`NoteRunGone`、`WithdrawWaitingTx`、`WithdrawTurn`、`WithdrawTurnBySender`、`WithdrawnNote`、`FlushIfRunning`、`FlushOnceRunning` | |
| `start.rs`：`restart_bot_with*`、`ensure_current_host_fence`、`busy_reason_locked`、`settle_restart_intent`、`restart_stop_and_start`、`restart_start`、`left_down_by_restart`、`resume_restart_locked`、`resume_credential_rotation_locked` | `Service.RestartBot`（4i `Lifecycle.RestartBot`）、`RestartBotWith`、`RestartBotWithHostFence`、`RestartStart`、`LeftDownByRestart`、`ResumeRestartLocked`、`ResumeCredentialRotationLocked`（4i `RestartLifecycle` 的簽名；`Locked` 由呼叫端持鎖） | restart intent TTL 15 分 |
| `start.rs`：`restart_child_in_pane*` | `Service.RestartChildInPane`、`RestartChildInPaneWith` | ctrl+c 兩次、pane 輪詢 20 次，間隔 500 ms 走 `ports.Clock` |
| `start_send.rs`：`prompt_starting*`、`accept_locked`、`kick`、`start_with`、`start_stopped`、`resume_after_boot`、`resume_waiting` | `PromptStarting`、`PromptStartingOrQueue`、`PromptStartingOrQueueWithShareToken`、`Kick`、`StartForWaiting`、`ResumeAfterBoot` | 讀不到主機的 bot 30 秒後重看 |

SQL 逐字取自 Rust（`sql.go`），`rustsource_test.go` 以字面路徑讀 `start.rs`、`start_send.rs`、`am-base/src/db.rs` 比對。

組裝端要提供（`start.Deps`，任一為 nil 時 `New` 拒絕）：

- `Events`（`message_added`、`turn`、通用事件；Go 尚無通用 emit 介面）、`Status`、`Queue`、`Settle`（`*runstate.Settler`）、`Messages`（`*messages.Service`）。
- `Forks`：config 的 `fork_from`。`Naming`：config 的 `agent_name`（label slug＋id 尾 6 碼，Go 尚未移植）。
- `Hosts`：fence、`IsCurrent`、`Home`、`target_epoch`（Go 尚未移植）、`RunIfCurrent`、本機／遠端 stdout、`ExecIfCurrent`。`Routes`：bot 的 herdr session、對應的 `HerdrClient`（`*herdr.Client` 直接滿足）、連線狀態、`watch_pane_on_session`。
- `Identities`：身份查詢、偵測、登入快取與重驗、`ensure_claude_onboarded`（Go 尚未移植）。`Preflight`：kind 安裝檢查、claude hook 預檢、pretrust、移交拒絕、`expert_host_gate`、`launch_rev`（後兩者 Go 尚未移植）。
- `Launcher`：`start_environment`＋`start_persona`＋`start_launch_args` 前段（pane env、受限 cage、agent md、persona 檔／codex profile、herdr skill、model／overlay、`policy_rev`）整段，回 `LaunchPlan`。正式實作是 `start.ServiceLauncher`，由 `runwire.Run.StartLauncher`（`start_launcher*.go`）組出。`daemon_url_injected`、codex `instant_interrupt`、agy send-now 與 CLI 版本紀錄由本套件做。
- `Jobs`（`background_jobs` 的 `Refresh`／`Known`）、`Intents`（restart intents 的 prepare／complete／abandon／fail，Go 尚未移植）、`Holds`（`restart_hold` 的行程內計數 hold，Go 尚未移植）、`Stopper`（`*stop.Service` 的 `StopForRestartLocked`／`StopForRestartIfIdleLocked`／`RunAlive`／`FailInFlight`／`TurnUnwritable`／`BackToRunning`）、`Exits`（`queue.Service.MarkRunExited`，回傳值由轉接層丟掉）。
- `Child`（`client_for_run`、`dead_panes::execution_target`、子 agent 的 permission＋overlay＋`launch_model_bot`＋model 參數、adopted capture，Go 尚未移植）、`ChildSafety`（`child_reconcile_safety` 的 grace／name-taken hold，Go 尚未移植）。
- `Prompts`（2l `prompt.Prompts` 的 `CheckSameText`／`AnswerForTurn`／`MaintenanceRefusal`／`QueueInsertError`／`PublishPromptMessage`、`prompt.Orchestrator` 的 `PromptFromAPI…`／share token 版、reply quote compose）、`Sends`（附件解析與綁定、share token、ledger ingest、agy 圖片快照、`idle_sleep_wake_locked`）。`start.Relay` 對應 2l `prompt.RelaySrc` 的欄位子集，由轉接層換算。
- `Flags`（`[codex] instant_interrupt`、`[agy] send_now_steer`、`[claude] exclude_dynamic_system_prompt`）、`Transcripts`（本機 `transcript_stage`、`rewind::anchor`，Go 尚未移植）、`Nudges`（2l `prompt.Nudger` 的 `PriorRunEndedBusy`／`BusyBeforeRestart`／`Arm`）、`Effects`（2l `prompt.ResumeMenu.AfterStart`、`prompt.Slash.ApplyGrokStartupEffort`、codex 開機版本讀取與 notice 擷取、shim PATH 行、agy 對話複製）、`API`（api bot 原生啟動）。

延後的 Rust 測試：讀 bot 失敗與讀不到主機（shadow store 執行期禁 DDL，無法製造讀錯）、停止端撤回寫不進（屬 `lifecycle/stop`）、送出只送一次（屬 queue flush）、persona／`AM_PERSONA_FILE`（屬 `Launcher`）、撞名接回後經 queue flush 與 `hookrecv` 收尾的兩條、`settle_once` 收斂（屬 `runstate.Settler`）；tab 的停止與搬移各條屬 `lifecycle/stop`。

## 行程樹與記憶體探測（`internal/memproc`，P3-1f）

- 主機行程探測一律經 `ports.HostRuntime`（取 fence）與 `ports.HostExecPort`（執行）；套件本身不 `exec`，平台無關，三平台都能編。
- `LivePaneProbe` 實作 `ports.PaneProbe`：`Dump`／`ShellTree` 執行 `psTreeEnv`（行程表＋環境段＋起始時間段，格式同 Rust `memproc::PS_TREE_ENV`），`ListenPorts` 在本機執行 `lsof -Fpn` 並解析；遠端回空、不為它多開一趟。`NewLivePaneProbe` 依平台挑 `Native`（linux→`ProcFS`、windows→`WindowsProbe`、其他→nil，走 lsof）。lsof 讀取與 Rust 一樣只看 stdout、不看 exit code（pane 子樹的行程在取樣與 lsof 之間結束很常見，exit 1 仍有有效輸出）；只有 Exec 出錯（逾時、起不來）才算讀不到。`ProcEnv` 本套件不用（環境已在 dump 內）。
- `Service` 提供 `Processes`（`GET /mem/processes`）、`Kill`（先篩選、再以「確認身分＋送訊號」同一趟腳本送出，見 `killScript`）、`Sample`（機器記憶體／CPU／瀏覽器分頁／各專案合計）、`Poll`（只在變動 ≥1 MiB 或信號改變時推送）。
- 消費端介面：`HostSource`（主機清單與連線狀態）、`BotDirectory`（bot 名稱與專案，已刪除的 bot 不計入專案合計）。`Emit` 對應 Rust 的 `mem_updated`。
- Daemon 自身判定：`DaemonExes` 由呼叫端傳入（Rust 的 `agents-managerd` 與 Go 執行檔名都要列），不寫死在套件內。
- 待辦（未做）：`kids_cache` 的 DB 讀取（`live_bots`、`active_runs_by_bot`、`last_turns_by_bot`）等 P3-1i 與 P3-1a2 的 SQL 層合併後補；Linux 原生 `/proc` 子樹與 socket 掃描（Rust `linux_subtree_dump`、`listen_fpn`）未移植，目前以 `ps`＋`lsof` 經 port 取得同一組事實（較慢，結果相同）。

## 分享頁的安全檢核（`internal/share/core`，P3-5c 部分移植）

對照 `crates/am-share/src/share/`。本單只移植不碰 DB 以外 I/O 的部分與 store 層；其餘項目見「未移植」。

| Rust 來源 | Go | 語意與轉譯範圍 |
|---|---|---|
| `multipart.rs::file_part` | `FilePart` | 只取 `file` 欄位；boundary、Content-Disposition、引號與 `%22` 規則照 Rust；頭部非 UTF-8 拒絕。錯誤以 `ErrBadMultipart`／`ErrNoFile` 表示（對應 `bad_multipart`／`no_file`） |
| `portal_ooxml.rs::valid_for` | `ValidFor` | 只讀 ZIP central directory，逐欄位對應 Rust（旗標白名單、ZIP64 extra 拒絕、重疊本地項目拒絕、4096 項與 1 MiB central 上限、512 MiB 未壓縮上限）。`MaxUpload`（25 MiB）與 `portal::MAX_UPLOAD` 同值，portal 移植時共用這個常數 |
| `folder.rs`（政策與路徑） | `FolderRoot`、`RemoteFolderRoot`、`CheckNewFolderName`、`UnsafeFolderReason`、`CheckExistingFolder`、`ValidateWorkspacePath`、`DaemonOwnedWorkspace` | 路徑比對一律以元件（component）為單位，對齊 Rust `Path::starts_with`／`parent`／`file_name`；`CreateNewFolder`（`folder_unix.go`）0700、同名 409 `folder_exists`；非 unix 回 `unsupported_on_windows`（fail closed）。`expandHome` 與 `tools`／`lifecycle/setup` 各一份複本，待 P3-0i 合併 |
| `folder.rs::instructions`、`folder.rs::ensure_inbox`、`folder.rs::read_md` | `Instructions`、`EnsureInbox`（`folder_bound_unix.go`） | 全部檔案操作走 `internal/fsbound`：`OpenBoundDir`／`OpenBoundFile`／`OpenEntry`（每一層 `O_NOFOLLOW`，非一般檔不讀）、`ReadDirBound`、`MakeNewDir`（`mkdirat` 0700；已存在改走 `OpenDirEntry`，對齊 Rust `create_bound_child` 的 EEXIST 分支）。記憶檔排序（`MEMORY.md` 先、其餘字典序）、上限（每檔 32 KiB、總計 96 KiB、記憶最多 64 個）、截斷停在完整 UTF-8 字元、非 UTF-8 或空白檔略過，全部照 Rust。`EnsureInbox` 資料夾不存在就失敗（`fs.ErrNotExist`），不重建。非 unix：`EnsureInbox` 回 `unsupported_on_windows`，`Instructions` 回空字串（不載入指示，fail closed） |
| `svg_check.rs`（well-formed 檢核，SPEC §20） | `CheckSVG`、`CheckSVGBytes`、`SvgReminder`、`SvgRequestID`、`SvgVersionFingerprint`、`SvgTracker`（`Claim`／`MarkBroken`／`MarkHealthy`／`Forget`／`PlanCheck`） | 不是 script／事件屬性／外部參照／foreignObject 的安全過濾（Rust 沒有那些規則，Go 也不加）。quick-xml 0.41 的 reader 子集自寫在 `svgxml.go`：文字與 `&` 參照、標籤與屬性迭代器（`AttrError` 各種位置與訊息）、結束標籤名稱比對、PI／註解／CDATA、DOCTYPE 內部子集狀態機、BOM（位置不計 BOM，與 Rust 一致）。錯誤位置與訊息以 golden 表逐位元組對齊 |
| `store.rs`（表操作） | `RestrictedWorkspace`、`Profiles`、`SharedIDs`、`InsertShareBot`、`DeleteRestricted`、`QueueKeep`、`PendingKeeps`、`SettleKeep`、`ForgetKeep`、`NoteKeepFailure`、`HostOfBot`、`IsActiveShare`、`Share`、`IsTrusted`、`SetAllowEmbed`、`EmbedAllowed`、`NewToken`、`TokenHash`、`TokenShapeOK`、`SetShareEnabled`、`EnableShare`、`RotateShare`、`DisableShare`、`ResolveShare`、`TouchShare`、`RevokeBot`、`ProjectShareIDs`、`RevokeProject` | 讀走 `CoreStore.Read`，寫走 `CoreStore.Write`（交易內只用傳入的 `q`）。`SetShareEnabled` 的交易語意照 Rust（初次開啟失敗整段回滾，不留公開 token）。`RacePoint` 是測試接縫（對應 `race_point::hit`），正式路徑為 nil |
| `budget.rs`（本機部分） | `Measured`、`Place`（本機變體）、`MeasureLocal`（`budget_unix.go`）、`Refresh`、`IsFull`、`Sweep`、`Cached`、`SandboxMaxBytes`、`RefreshEvery` | 量測走 `internal/outbox` 的 `TreeUsage`／`OpenTrustedDir`（新增，對齊 am-base 的 `tree_usage`／`open_trusted_dir`：fd-bound、不跟符號連結、深度 0 跳過 `.am-share-keep`、200000 項與 32 層上限）。位置用一條 SQL 讀 `shared_bots`＋`projects.host`；讀不到回 `ErrUnavailable`（fail closed）；非 `local` 主機見下方「已知差異」的遠端段。快取「同位置才重用」與巡邏「只有巡邏量到的值才成為下一輪的上一次」照 Rust。|

### 與 Rust 的已知差異

- `folder::instructions`、`folder::ensure_inbox` 的 Go 版只接本機資料夾。Rust `remote_fs.rs` 的同名方法是 SSH 遠端腳本版（`instructions_script`、`ensure_inbox_script`），屬遠端 site 單，尚未移植；`remote_fs_tests` 的 `instructions_normal_and_limits` 同樣歸那一單。
- `ensure_inbox` 的建目錄沒有新增 fsbound 函式：`MakeNewDir`＋`OpenDirEntry` 組出與 Rust `create_bound_dirs_mode(…, 0o700)` 相同的語意（`mkdirat` 後以 `O_NOFOLLOW|O_DIRECTORY` 打開，已存在的符號連結直接失敗）。Rust 的 `create_private_base`（base 不存在時逐層建立）不移植：Go 版 base 不存在即失敗，對齊 Rust `ensure_inbox` 在呼叫前的 `is_dir` 檢查。
- `store::migrate` 未移植：`shared_bots`／`bot_shares`／`share_reply_visible`／`share_keep_pending` 的建表與舊表遷移由 Rust 的 `SCHEMA_VERSION` 與 `fresh.sql` 負責，Go 只讀寫。
- `store` 的寫入每句包在 `BEGIN IMMEDIATE` 交易內（Rust 為 autocommit）；最終資料相同，鎖的粒度不同。
- `ShareFolderIn` 只有型別，`kind` 的 internally-tagged 解碼留到路由接線（serdejson 嚴格解碼）。
- `TouchShare` 照 Rust 的 `let _ =`：錯誤不回傳。
- 大小寫：`UnsafeFolderReason` 在 `runtime.GOOS == "darwin"` 時，家目錄、資料目錄、系統目錄與帳號目錄（`.ssh`、`.claude*`、`Library`…）的元件比對改為不分大小寫（寧可多擋），其他平台維持區分大小寫。Rust 沒有這條分支：`EvalSymlinks` 保留輸入大小寫，預設不分大小寫的 APFS 上 `~/.SSH`、`~/library`、`/users/<名>` 會繞過比對。`legacyDataDirWorkspace` 的 `shared-bots` 路徑比對仍是精確比對（失敗即拒絕，不放寬）。
- `FilePart` 回的是**未清理**的檔名（照 Rust `file_part` 的輸出）。清理成上傳檔名（`portal::clean_upload_name`）必須由 portal 單接上，不可在 multipart 層替它清理，也不可讓 portal 之外的呼叫端直接把 `FilePart.Name` 當成儲存名。

### budget 的已知差異

- 遠端（#2544）：`core.RemoteBudget`（`ConnKey`／`Measure`／`Connected`／`PruneOutbox`）由 `admin.RemoteBudget` 轉接 `Resolve`＋`RemoteSite.Measure`／`PruneOutbox`，`SetRemoteBudget` 設定。`Place` 帶 `Host`＋`Conn`（`FencedConn` 指標字串，對應 Rust `Weak::ptr_eq`：換連線即新位置）。沒設定、主機沒有連線、量不到或量測沒帶主機一律 `ErrUnavailable`（分享頁 503）且不記值。`Sweep` 遠端主機未連線整個跳過；連上先做 outbox 保留政策（14 天／500 MiB／1000 檔，失敗只 warn）再只量受限分享。啟動時 `wireShareBudget`：非 `ModeLive` 或沒有 `SiteEnv` 一律不設（影子模式不量遠端）；`ModeLive` 的 `SiteEnv` 正式實作等 P4 切換。
- `Sweep` 的列表查詢失敗回 `error`（Rust 記 warning 後回空清單），由呼叫端決定記錄方式；逐顆量測失敗照 Rust 跳過。Go core 目前沒有 tracing，量測失敗只是「不擋、不通知」。
- 非 unix：`MeasureLocal` 回錯誤，`IsFull` 因此視為沒滿，與 Rust 的 Windows stub 同行為（量不到不擋）。
- Rust 的 `set_cached_for_test`／`clear_cached_for_test`（test-hooks）未匯出，Go 測試用套件內的 `clearCached`。

### 測試對照（Rust → Go）

| Rust 測試 | Go 測試 |
|---|---|
| `multipart::tests::the_file_field_comes_out_byte_for_byte` | `TestFilePartTheFileFieldComesOutByteForByte` |
| `multipart::tests::anything_off_shape_is_refused` | `TestFilePartAnythingOffShapeIsRefused` |
| `multipart::tests::a_boundary_prefix_inside_the_content_is_not_a_delimiter` | `TestFilePartABoundaryPrefixInsideTheContentIsNotADelimiter` |
| `multipart::tests::a_filename_with_a_semicolon_or_an_equals_sign_survives` | `TestFilePartAFilenameWithASemicolonOrAnEqualsSignSurvives` |
| `portal_upload_tests::issue_826_…`（ooxml 結構部分；classify 與 MIME 對應屬 portal） | `TestOOXMLValidForRequiresTheThreePartsAndTheRootIsPerFormat`、`TestOOXMLOverlappingLocalEntriesAreRefused`、`TestOOXMLEntryCountLimitIsEnforced`、`TestOOXMLCentralDirectorySizeLimitIsEnforced` |
| `folder::tests::dangerous_folders_are_refused` | `TestDangerousFoldersAreRefused` |
| `folder::tests::remote_root_follows_the_remote_home_only_for_tilde_paths` | `TestRemoteRootFollowsTheRemoteHomeOnlyForTildePaths` |
| `folder::tests::new_folder_names_are_plain` | `TestNewFolderNamesArePlain` |
| `folder::tests::a_new_folder_never_reuses_an_existing_one_and_existing_ones_resolve_symlinks` | `TestNewFolderNeverReusesAnExistingOneAndExistingOnesResolveSymlinks` |
| `folder::tests::only_daemon_created_workspaces_are_trashable` | `TestOnlyDaemonCreatedWorkspacesAreTrashable` |
| `folder::tests::instructions_load_md_and_memory_but_never_follow_symlinks_out` | `TestInstructionsLoadMDAndMemoryButNeverFollowSymlinksOut` |
| `folder::tests::oversized_instruction_and_memory_files_load_their_first_32k_with_a_note` | `TestOversizedInstructionAndMemoryFilesLoadTheirFirst32kWithANote` |
| `remote_fs_tests::ensure_inbox_normal_and_folder_missing`（本機資料夾版） | `TestEnsureInboxNormalAndFolderMissing` |
| `remote_fs_tests::ensure_inbox_symlink_is_untrusted`（本機資料夾版） | `TestEnsureInboxSymlinkIsUntrusted` |
| `svg_check::tests::the_real_case_missing_space_between_attributes_is_caught_with_line_and_column` | `TestSvgTheRealCaseMissingSpaceBetweenAttributesIsCaughtWithLineAndColumn` |
| `svg_check::tests::well_formed_svgs_pass` | `TestSvgWellFormedSVGsPass` |
| `svg_check::tests::invalid_utf8_bytes_are_caught_even_when_the_lossy_text_is_well_formed` | `TestSvgInvalidUTF8BytesAreCaughtEvenWhenTheLossyTextIsWellFormed` |
| `svg_check::tests::invalid_utf8_with_utf8_encoding_declaration_is_still_caught` | `TestSvgInvalidUTF8WithUTF8EncodingDeclarationIsStillCaught` |
| `svg_check::tests::valid_utf8_bytes_go_through_the_xml_check_unchanged` | `TestSvgValidUTF8BytesGoThroughTheXMLCheckUnchanged` |
| `svg_check::tests::other_shapes_quick_xml_lets_through_are_caught` | `TestSvgOtherShapesQuickXMLLetThroughAreCaught` |
| `svg_check::tests::numeric_character_references_must_name_xml_characters` | `TestSvgNumericCharacterReferencesMustNameXMLCharacters` |
| `svg_check::tests::a_bare_ampersand_in_an_attribute_value_is_caught` | `TestSvgABareAmpersandInAnAttributeValueIsCaught` |
| `svg_check::tests::the_same_error_on_the_same_file_has_one_request_id` | `TestSvgTheSameErrorOnTheSameFileHasOneRequestID` |
| `svg_check::tests::version_fingerprint_tracks_file_metadata_episode_and_contents` | `TestSvgVersionFingerprintTracksFileMetadataEpisodeAndContents` |
| （新增，Rust 無對應）episode 世代與 claim／PlanCheck 語意 | `TestSvgEpisodeGenerationAdvancesOnlyAfterARepair`、`TestSvgClaimSkipsTheSameVersionAndPlanCheckFiltersSVGs`、`TestSvgCheckGoldenTable` |
| `budget::tests::the_sandbox_counts_workspace_inbox_and_outbox_but_not_symlink_targets` | `TestSandboxCountsWorkspaceInboxAndOutboxButNotSymlinkTargets`（另加 `.am-share-keep` 不計） |
| `budget::tests::a_missing_workspace_is_zero_and_the_budget_is_full_at_one_gib` | `TestMissingWorkspaceIsZeroAndTheBudgetIsFullAtOneGiB` |
| `budget::tests::a_tree_deeper_than_the_walk_is_truncated_and_counts_as_full` | `TestTreeDeeperThanTheWalkIsTruncatedAndCountsAsFull` |
| `budget::tests::a_truncated_count_is_full_even_when_the_bytes_are_small` | `TestTruncatedCountIsFullEvenWhenTheBytesAreSmall` |
| `budget::tests::a_symlinked_outbox_is_refused_not_measured` | `TestSymlinkedOutboxIsRefusedNotMeasured` |
| `budget_remote_tests::a_broken_lookup_fails_closed_and_keeps_the_last_measurement`（本機版） | `TestAnUnreadablePlaceFailsClosedAndKeepsTheLastMeasurement` |
| `budget_remote_tests::a_measurement_from_the_old_place_is_never_reused`（工作目錄換了的本機版） | `TestAMovedWorkspaceIsRemeasured` |
| `share_tests` 的 `is_full`、`sweep`（同一段滿只報一次）本機部分 | `TestIsFullMeasuresTheRestrictedBotAndReusesAFreshValue`、`TestIsFullIsFalseForTrustedAndUnknownBots`、`TestSweepAnnouncesANewlyFullBotOnce` |
| （新增，Rust 無對應）非 `local` 主機 fail closed；`addSaturating` 不回繞 | `TestANonLocalHostFailsClosed`、`TestAddSaturatingNeverWraps` |
| `budget_remote_tests::a_remote_restricted_bot_is_measured_over_ssh_and_remembered` | `TestARemoteRestrictedBotIsMeasuredAndRemembered`（core，假 RemoteBudget）、`TestTheRemoteBudgetMeasuresTheSharedBotOnItsHostAndNamesThatConnection`（admin，真腳本） |
| `budget_remote_tests::remote_is_full_fails_closed_when_there_is_no_fresh_value_and_no_way_to_measure` | `TestRemoteIsFullFailsClosedWithoutAFreshValueOrAWayToMeasure`、`TestTheRemoteBudgetReportsAMeasurementItCannotTrust` |
| `budget_remote_tests::remote_is_full_fails_closed_and_does_not_cache_when_unreadable_child_exists` | 腳本層由 `TestMeasureFailsClosedWhenWorkspaceOrOutboxHasUnreadableDescendant` 釘住；budget 層的「量不到不記值」同上一列 |
| `budget_remote_tests::the_sweep_prunes_then_measures_remote_bots_skips_down_hosts_and_announces_a_full_one_once` | `TestTheSweepPrunesThenMeasuresRemoteBotsSkipsDownHostsAndAnnouncesOnce`、`TestTheRemoteBudgetPrunesTheOutboxWithTheSharePolicy` |
| （新增，Rust 無對應）遠端守門與接線 | `TestRemoteGuardsFailClosed`、`TestAnotherConnectionIsADifferentPlace`、`TestAFullRemoteValueIsRecheckedWhileAnEmptyOneIsReused`、`TestASweepWithoutARemoteBudgetSkipsRemoteHosts`、`TestAFailedPruneStillMeasuresTheRestrictedBot`、`TestTheRemoteBudgetTellsConnectionsAndHostsApart`、`TestTheRemoteBudgetRefusesLocalAndUnknownBots`、`TestTheSharePruneLimitsMatchRust`、`TestOnlyALiveDaemonMeasuresRemoteShareBudgets`、`TestBuildingTheShadowCoreLeavesRemoteShareBudgetsUnmeasured` |

`store.rs` 沒有自己的 Rust 測試（行為由 portal／share 測試間接釘住）；Go 的 `store_test.go` 依 Rust 文件註解釘住下列行為：token 形狀與雜湊、重複開啟不重發 token、重產使舊連結失效、關閉後不可解析、`allow_embed` 只對信任分享生效、已刪 bot／專案不可解析、專案刪除回傳並撤銷連結、保留佇列的 seq 只結清同一版。

### svg_check 的已知差異

- `mtime`／`ctime` 以 `int64` 奈秒傳入（Rust 為 `i128`）：可表示 1678–2262 年；之外的時間戳在 Go 端會截斷。檔案系統實際不會有這個範圍的時間戳。
- `check_file`、`spawn_check` 已移植到 `internal/share/svgcheck`（#2511，見「分享 bot 的 SVG 照片內嵌與背景檢查」）。
- `PlanCheck` 的大小以 `*int64` 表示（nil＝Rust 的 `size` 缺欄位，即 -1）。
- 接線時必須保留 4 MiB 上限：`CheckSVG` 本身不限大小，超過 `SvgMaxCheckBytes` 的檔呼叫端要跳過（Rust `check_file` 同此規則；`PlanCheck` 只負責不重複排隊）。查不完不如不查。

### 差分驗證（未提交）

OOXML 與 multipart 各以 Rust 原函式（直接編譯 `portal_ooxml.rs`、`multipart.rs` 原檔）對拍：隨機變異 ZIP（改欄位、截斷、插入、重複）10 萬例、multipart 4 萬例，判定與輸出位元組全部一致。對拍程式不入庫（需要 Rust 工具鏈），以備後續單重跑。

svg_check 以同樣方式對拍：Rust `check_bytes` 的原檔（編譯成獨立小程式）與 Go 對同一批位元組輸入，共 7 萬例（隨機變異）加上手寫邊角，錯誤的行、欄、訊息全部一致。固定對照表存於 `internal/share/core/testdata/svg_check_golden.tsv`（604 列：手寫 204 例含 Rust 測試輸入，隨機變異 400 例），由 `TestSvgCheckGoldenTable` 逐列比對。

### 未移植（停下回報）

- `budget.rs` 遠端部分：`sweep` 的遠端列、`refresh`／`measure_at` 的遠端分支、`place_of` 的遠端 `Place`，與 `remote_fs` 的 `measure`／`prune_outbox`，歸遠端 site 單（本機部分已於 P3-5c3 移植，見上）。
- `portal_upload_tests` 的 classify 部分與 `portal.rs` 其餘：屬 portal 單。
- `portal::clean_upload_name`：`FilePart` 回的檔名尚未清理，必須由 portal 單接上（上傳檔名的清理與儲存名決定在 portal 層完成）；本單不實作。

## P3 設定唯讀層（P3-0l，`internal/ports.ConfigReader`、`internal/config.Reader`）

- 正式實作 `config.Reader`（`config.OpenReader`／`config.OpenReaderFromDataDir`，`ModeLive`）透過 `ports.LocalFS` 只讀 `config.toml`，**絕不建立或重新編碼使用者的 `config.toml`**；檔案不存在回傳與 `am-config::ConfigFile::default()` 一致的預設值，dangling symlink 拒絕開啟。
- `AgentsFresh(ctx)` 對齊 Rust `ConfigStore::agents_fresh`：比對檔案 SHA-256 內容指紋（同 mtime 原子替換也能偵測），熱重載的區段同 `Store.Fresh`（見「config.toml 寫入」），含 `[agents]`（`instructions_file`、`projects` 支援單字串或字串陣列、`user_time_zone` 預設 `Asia/Taipei`、`model_mode` 預設 `claude`、`fleet_operators`）與 `[updates]`；空檔、讀取失敗或壞 TOML 保留記憶體舊值，修好後同 mtime 仍重新載入。`Codex`（`instant_interrupt`、`stop_hook`）與 `Judge`（`enabled`、`projects`、`key_file`、`endpoint`、`model`、`timeout_ms`、`max_per_hour`、`translate_min_probability`）維持啟動時快照。
- 組裝端用的是 `config.StoreReader`（包 `config.Store`），不另開 `Reader`。
- 接線：P3-2f `internal/lifecycle/setup` 已改用 `ports.ConfigReader`（移除重複的 `setup.Config`／`setup.AgentsConfig`）；P3-2h `judge` 已合入 `main`，其 `judge.Config` 待改接 `ports.ConfigReader` 並讀 `Snapshot(ctx).Judge`（型別為 `ports.JudgeConfig`，預設值見 `ports.DefaultJudgeConfig()`）。

## P3 排隊佇列、額度暫停與立即插隊（P3-2j，`internal/lifecycle/{queue,turnctl}`）

本單只有元件，**沒有接任何路由、巡邏或啟動步驟**。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `turn_controller` 的佇列邊（`claim_queued`、`return_to_queue{,_unspent}`、`retract_queued`、`fail`） | `turnctl.{ClaimQueued, ReturnToQueue, ReturnToQueueUnspent, RetractQueued, FailOn, SetStatusOn}` | CAS，回 `Outcome`；呼叫端傳交易或連線 |
| `relay_grant`、`queue.rs` 的 guard SQL | `turnctl.{RelayAllowedSQL, QueuedTurnGrantsOKSQL, ScheduledTurnAllowedSQL, WithdrawnAssignment}` | `TestGuardSQLMatchesRust` 比對 Rust 原文 |
| `queue::flush_queued_locked` | `Service.FlushQueuedLocked(ctx, guard)` | 沒有持有中的 bot 鎖回 `ErrBotLockNotHeld`；認領之後不受呼叫端取消影響 |
| `schedule_flush_queued`、`schedule_flush_retry`、`rearm_queue_retries{,_with}`、`pending_queue_retries` | `Service.{ScheduleFlushQueued, ScheduleFlushRetry, RearmRetries, RearmRetriesWith, PendingRetries}` | 每 bot 一個 timer；關機後呼叫不做事 |
| `defer_queued_turn`、`put_back`、`release_claim`、`revoke_*`、`mark_run_exited{,_proved}` | `Service.{PutBack, ReleaseClaim, RevokeQueuedTurn, RevokeOrphanedQueuedTurns, RevokeAllOrphanedQueuedTurns, MarkRunExited}` | |
| `quota_hold::{blocking_hit, stamp_queued, backfill_once, recheck_in, bounded, recently_held}` | `Service.{BlockingHit, StampQueued, BackfillOnce, RecentlyHeld}`、`RecheckIn`、`Bounded` | 憑據 JSON 與 Rust 同欄序 |
| `send_now::{supported, gate, deliver, steer_delivery}` | `Supported`、`Gate`、`GateForRun`、`SendNow.{Deliver, SteerDelivery}` | |
| `queued_send_now` | `Service.SendQueuedNow`、`ScreenHasQueued`、`ScreenOffersSendNow` | 自己取 bot 鎖 |

- 後續單注入（`queue.Deps` 與 `SendNow`）：`Delivery`（P3-2k）、resume 選單（P3-2l）、`NoteRunGone`（P3-2m）、interruption（`SendNow.Interruption` 直接給 `*stop.Service`）與 interrupt grace（`internal/lifecycle/stop`，接線單注入）、claude working report（P3-2p）；`Owed`、`ResumeGate`、`RelayQueueDenial`、agy busy、composer warning、`RestartInProgress` 尚未指定單號。
- 接線時：啟動呼叫 `RearmRetries`（回錯要重試）、各主機工具偵測完呼叫 `BackfillOnce`、`messages.Hooks.ScheduleFlushQueued` 接 `Service.ScheduleFlushQueued`、全行程只建一個 `Service`。
- 鎖序：bot 鎖在外；`Service.mu` 是葉節點。`CoreStore.Write` 的 callback 裡不呼叫 `Read`、`EmitTurn` 或任何注入介面（`Gates.IdleReceiptState` 例外，它拿同一個連線讀）。
- 已知差異：timer、讀取失敗次數與回填狀態掛在 `Service` 上（Rust 是以 boot id 分的 static）；`PendingRetries` 明確檢查 `conversations.bot_id` 型別為 TEXT（Go driver 會靜默轉型，sqlx 會報錯）。
## P3 Codex Rollout 掃描與結構化歷史（P3-2d，`internal/lifecycle/codexrollout`）

已接線 P3-0k（`ports.LocalFS` 與 `ports.StdioSpawner`）：

| Rust 來源 | Go `internal/lifecycle/codexrollout` | 備註 |
|---|---|---|
| `delivery::codex_user_text` | `CodexUserText`（`rollout.go`） | 嚴格比對 `response_item`/`message`/`user` 且所有 `content` 段皆為 `input_text` |
| `codex_rollout::{is_turn_prompt_candidate, is_task_complete_candidate, codex_reply_for_turn, codex_outcome_for_turn, codex_latest_reply_since, turn_since}` | `IsTurnPromptCandidate`、`IsTaskCompleteCandidate`、`CodexReplyForTurn`、`CodexOutcomeForTurn`、`CodexLatestReplySince`、`TurnSince`（`rollout.go`） | JSON 走 `internal/serdejson`，時間走 `internal/rstime`，`TurnSince` 對齊 `ISOMillis` |
| `codex_rollout_turn::{Proof, NativeOutcome, for_prompt, for_latest}` | `Proof`、`NativeOutcome`、`ForPrompt`、`ForLatest`（`turn.go`） | 1:1 保留 native turn boundary／時間單調／`completed_at` 檢查 |
| `codex_rollout_scan::{NegativeCache, ReadSet, ScanLimits, read_in_flight_suffix, read_hookless_suffix, read_suffix_with}` | `NegativeCache`、`Scanner`（`ReadInFlightSuffix`、`ReadHooklessSuffix`、`ReadSuffixWith`）（`scan.go`） | 走 `ports.LocalFS`（`OpenRegular`、`StatIdentity`、`FileHandle.ReadAt`/`Stat` 含 `read_exact` 長度檢查、`Instance.Known` 判斷）；單調時間走 `ports.Clock` |
| `codex_history::{Binding, ItemKind, Item, TurnInfo, Page, HistoryError, HistoryConn, HistorySource, CodexHistoryHost, CodexHistoryState, HistoryHook, Evidence, Counts, Mark, parse_items_page, parse_turns_page, is_user_text, reply_after, eligible, mark, prompt_landed, exact_reply, interrupted_after, AppServerSource, StubSource}` | 同名型別與函式（`MarkBaseline` 對應 `mark`、`CurrentCounts` 對應 `counts`、`NewLocalOnlyStubSource` 對應 `local_only`）（`history.go`） | `AppServerSource` 透過 `ports.StdioSpawner`/`ports.StdioProcess` 溝通 JSON-RPC；`HistoryHook`/`StubSource` 直接可用 |
## P3 hook 接收的純邏輯（P3-2o 第一段，`internal/lifecycle/hookrecv`）

本段只有不碰 DB、不做 I/O 的部分，**沒有接任何路由**；`process*` 在 `lifecycle/hookproc`（下面第六批）；`replay_spool`、`drain_remote` 在 `lifecycle/spoolreplay`（下面第五批）。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `hook_body::HookBody` | `HookBody`、`DecodeHookBody` | serde 的預設值與嚴格解碼 |
| `hookrecv::{classify, HookKind, FailureReason, classify_failure, provider_matches_kind, is_claim_collision, hook_session_id, interrupt_targets_turn}` 與失敗原因文字處理 | `Classify`、`HookKind`、`FailureReason`、`ClassifyFailure` 等 | `HookKind` 的格式化、slog 與 JSON 只輸出事件種類名 |
| `claude_account_from_tools` | `ClaudeAccountFromTools` | |
| prompt 身份比對、`is_stale_resend`、`grok_reply_is_failure` | `prompt.go`（未匯出） | |
| `parse_drain_output`、`claim_script`、`ack_script`、`scan_script`、`status_body`、`read_spool_line`、`DrainGate` | `spool.go` | 三支腳本由測試直接讀 Rust 原始碼逐位元組比對；閘門時間用 `ports.MonoTime` |
| `hookrecv/codex_tool_blocks.rs::{scan, block_reason}` | `toolblocks.go` | rollout 路徑解析與讀檔未移植 |
| `spawn_hints::extract_pane_ids` | `internal/spawnhints.ExtractPaneIDs` | 寫入端見下表 |
| `lifecycle::screen::grok_limit_hit_line` | `internal/lifecycle/screen.GrokLimitHitLine` | |

`turn_controller` 與 `fence` 已移植（P3-0o）；`remember_prompt`／`prompt_of_turn`、`terminal_interrupted`、`settle_interrupt_echo` 在 `lifecycle/stop`（P3-2n）。

### 狀態機相依模組（P3-2o 第二批）

| Rust（`crates/am-base/src`） | Go | 說明 |
|---|---|---|
| `compacting` | `internal/compacting.Tracker` | 全域表改成顯式實例；`json_at` 回 `*string`（`nil`＝`null`） |
| `session_paused`（補標帳） | `internal/sessionpaused.Tracker` | `get_forced`→`Forced`；`forget_ended` 讀 `db.CoreStore` |
| `spawn_hints` 的 `record`／`for_host`／`consume`／`prune_stale`／`claim*`／`prune_dead_claims*` | `internal/spawnhints.Store` | 時間走 `ports.Clock`；host session 由 `Sessions` 提供 |
| `agent_relay` | `internal/agentrelay.Store` | TTL 走 `ports.Clock` 單調時間 |
| `transcript_read` | `internal/transcriptread`＋`ports.LocalFS.OpenRegular`／`Canonicalize` | `TranscriptRoots` trait→`Roots`；golden trace 不移植 |

三個記憶體帳（`Tracker`／`Store`）在組裝端各只能建一份。`spawn_claims` 的 v65 回填屬 schema migration，仍只在 Rust。

### 狀態機相依模組（P3-2o 第三批）

| Rust | Go | 說明 |
|---|---|---|
| `am-base::hook_inbox`（`dedupe_key`、`accept`、`pending*`、`mark_*`、`prune`） | `internal/hookinbox.Inbox` | 舊鍵比對與寫入同一筆交易；`migrate` 不移植 |
| `turn_close` | `internal/lifecycle/turnclose` | 宿主動作走 `ports.TurnCloseServices` |
| `poller::insert_external_turn`、`relay_watch::sender_turn_at` | `turnclose.InsertExternalTurn`／`SenderTurnAt` | |
| `lifecycle::agy_busy` | `internal/lifecycle/agybusy.Tracker` | 兩張全域表併成一把鎖；組裝端只建一份 |
| `lifecycle::resume_context` | `internal/lifecycle/resumecontext` | |
| `compaction::record`、`codex_screen_note` | `internal/lifecycle/compaction.Recorder` | 純解析仍在 `lifecycle/classify` |
| `delivery::transcript_user_text`、`claude_child_log::is_cli_echo`、`transcript_origin`、`delivery::codex_session_log` | `internal/transcriptread` | `lifecycle/stop` 改用同一支 `UserText` |
| `login_prompt::is_auth_failure_line`、`agy_screen::is_busy` | `internal/loginline`、`agyscreen.IsBusy` | |

### 狀態機相依模組（P3-2o 第四批）

| Rust | Go | 說明 |
|---|---|---|
| `private_files::append_private`、`hook_cmd::lock_spool_dir` | `ports.LocalFS.OpenAppendPrivate`／`LockExclusive`（`internal/localfs`） | 0600、不跟隨 symlink、只收一般檔；鎖是 `flock(LOCK_EX)`，與 hook 子行程互斥，等待可由 context 取消。Windows 回 `unsupported_on_windows` |
| `agy_support` 的 `status_json`、`has_statusline`、`model_slug_from_statusline`、`status_json_from_statusline`、壓縮列解析與 `PRE_COMPACT` 帳 | `internal/agy/statusline`（`Compactions` 由組裝端建一份） | 獨立套件：hook 子行程用的 `internal/agy` 不因此多帶相依 |
| `attach::deliver_text`／`delivered_texts`、`reply_quote::compose` | `internal/delivertext.Candidates` | |
| `agy_insert::confirm_by_input`、`held`／`note_held` 的代碼帳、`retain_runs` | `internal/lifecycle/agyinsert` | `agybusy.New` 收 `RunRetainer`，`RetainRuns` 一併清插話帳；插話本體（打字、畫面檢查）未移植 |

### 狀態機本體第一段：spool 重放（P3-2o 第五批，`internal/lifecycle/spoolreplay`）

| Rust | Go | 說明 |
|---|---|---|
| `hookrecv::{fold_spool, replay_spool, replay_spool_if_idle, replay_spool_locked, collect_locked}` | `Replayer.{fold, ReplaySpool, ReplaySpoolIfIdle, replayLocked, CollectLocked}` | `CollectLocked` 要求呼叫端傳入持有中的 `BotLockGuard`；併檔不隨 context 取消（Rust 丟到 blocking 執行緒跑完）；往 `.replaying` 追加拒絕 symlink（Rust 跟隨） |
| `hookrecv::{drain_remote, drain_remote_locked, note_fold_stuck}` | `DrainRemote`、`drainLocked`、`FoldStuck` | 遠端輸出被截斷時回錯、不 ack |
| `runners::hookrecv::{drain_remote_coalesced(_if_idle), finish_drain, spool_scanner_loop, scan_once, replay_local_spools, replay_host}` | `DrainCoalesced(IfIdle)`、`finishDrain`、`RunScanner`、`ScanOnce`、`replayLocalSpools`、`ReplayHost` | 背景工作走 `ports.BgTasks`，關機用 `New` 收的 life context |

`process_locked` 以 `spoolreplay.Processor` 注入（下一段移植）。組裝端要做的事：`Replayer` 只建一份；claim 呼叫以 `ports.WithExecOutputLimit` 解除 `MaxOutput`（同 Rust `ssh_exec` 無上限）；包一層 `HostExecPort` 的實作要把 ctx 傳下去。輸出仍被截斷時不 ack、計入 `FoldStuck`。

### 狀態機本體第二段：`process*` 的非完成分支（P3-2o 第六批，`internal/lifecycle/hookproc`）

| Rust | Go | 說明 |
|---|---|---|
| `hookrecv::{process, process_for, process_locked}`、`permission_notification` | `Processor.{Process, ProcessFor, ProcessLocked}` | `ProcessLocked` 要求傳入**同一顆 bot、持有中**的 `BotLockGuard`，滿足 `spoolreplay.Processor` |
| 移交／provider／agy 子對話判定、壓縮記號、主機換代與世代圍籬 | `processLocked`、`noteCompaction`、`admit` | 順序照 Rust |
| `UserInterrupt`、`TurnFailed`、兩種 `StatusLine`、`Compact*`、`SubagentEvent`、`SpawnHint`、`SpawnClaim`、`AskAnswered`、`RelayAnnounce`、`ClaimCollisionCheck`、`Identity` | `events.go` | 尚未移植的宿主動作收在 `hookproc.Host` |
| `confirm_delivery_by_tool_use`、`confirm_agy_pre_invocation_delivery`、`agy_turns::{older_owner, confirm_supplement}`、`consume_resume_session`、`relay_backfill`、`record_limit_hit_only` | `events.go`、`agy.go` | |

第三段（同套件 `submit.go`）：

| Rust | Go | 說明 |
|---|---|---|
| `open_terminal_submit`、`submit_is_late`、`submit_predates_turn`、`submit_prompt_id`、`steered_supplement` | 同名（`submit.go`） | 整段在 `Host.RunIfCurrent` 內、單一寫交易；事件發送在交易與 gate 之外 |
| `agy_turns::{not_idle, append_reply_tx, already_last}`、`agy_busy::stop_predates_evidence` 的降級 | `agyNotIdle`、`appendReplyTx`、`alreadyLast`、`processLocked` | |

第四段（同套件 `complete.go`，`TurnComplete`）：

| Rust | Go | 說明 |
|---|---|---|
| 收尾前置（背景工作、登入、codex 提示與限額、grok `grok_success_at`、agy `clear_stored`） | `beforeTurnComplete`、`processLocked` | |
| `TurnComplete` 分支、`fill_or_drop_late_hook`、`replace_fallback_reply`、`finish_after_kept_replies`、`recent_fallback_turn`、`fired_within` | `turnComplete`、`fillOrDropTx`、`replaceFallbackTx`、`recentFallbackTurn`、`firedWithin` | 回合 CAS、事件 id、使用者回音與回覆同一筆寫交易 |
| `hook_user_text`、`human_started_prompt`、`store_resent_prompt(_tx)`、`repeats_answered_prompt`、`upgrade_clipped_user_message` | 同名（`complete.go`） | transcript 只讀 `LocalTranscriptAllowed` 放行的路徑 |
| `codex_tool_blocks::record` | `logCodexToolBlocks`＋`hookrecv.LogToolBlocks` | 只記 log |

`CompleteWithNativeEvidence` 輸給畫面備援時，交易回滾後走遲到路徑（Rust 是 commit 一筆空交易，結果相同）。

接線前提：`hookproc.Host` 的實作（`prompt`／佇列、進度 watcher、登入與限額、`after_turn_end`）尚未移植。`lifecycle_tests/hookrecv` 只轉譯了各分支的代表案例（`hookproc_test.go`、`complete_test.go`）；`external_claim_tests` 等逐案對照尚未做。

接線約束（2447j，agy 與 interrupt 的轉譯差異；對照表 `reports/go-p3-2447-hookrecv-test-mapping.tsv`）：

- `Host.ContextLost(reason="resume_mismatch")` 的實作必須寫出與 Rust 同文字的 system note：`⚠️ 接不回原本的對話（接回去之後，實際回報的對話跟原本要接的不是同一個），已經開了新的對話——前面的脈絡沒有帶過來。`（`crates/am-lifecycle/src/lifecycle/start.rs:1110-1128`，前綴常數 `start.rs:1155`）。目前 `hookproc` 只斷言呼叫，note 文字未驗（`agy_tests.rs:117`，待接線）。
- `Host.AdoptStatuslineModel` 的正式實作**不可再寫 `runs.runtime_model`**：非 child bot 的寫入已由 `hookproc.adoptStatuslineModel` 完成，兩者二選一，由 hookproc 寫。child bot 待接線：Rust 同時改 child 設定（`daemon/src/app_ports_p13.rs` 的 `child_runtime_follow`，見 `daemon/src/agy_live.rs:127-137`）；Go 的 `adoptStatuslineModel` 對 child 跳過寫入，接線前 child 的 `runtime_model` 不會跟著 statusLine 更新。
- `RunOverlayProvider.BlockedReason`（`lcaux/background_jobs.go`）讀 `internal/lifecycle/blockedreason`（見「blocked 原因、dangerous rm 與問卷巡邏」）。`hookproc.Processor.BlockedReasonOf` 只涵蓋 agy 的兩個分支，正式路徑不用它。`agent_status=blocked` 的守門在 `RunJSON`（lcaux）；Rust `of` 本身不看狀態。
- 遠端 m4p 的 statusLine spool 排空（`agy_tests.rs:260-307`）：`spoolreplay.DrainRemote` 未接進 hookproc harness，待接線。
- 對話資料夾路徑政策（brain 目錄與 statusLine 摘要路徑，`agy_tests.rs:135-167`）由 `Host.TranscriptAllowed`／`LocalTranscriptAllowed` 決定；生產實作的逐案對照待接線，hookproc 測試只用 fake。
- `failed` 狀態、寬限（`expect_interrupt_echo`）與 echo 回收屬 `stop.Service`；hookproc 的 `Interrupts` 只記 `interrupted` 呼叫，`interrupt_hook_tests.rs:131-140、246、338` 待接 `stop.Service` 後補逐案斷言。
- `[agy] context_window_tokens` 的優先序（`agy_tests.rs:184-187`）需要設定注入，hookproc harness 尚無，待接線。

鎖序（由外到內，只准往內拿）：

1. **bot 鎖**（`ports.BotLock`，每顆 bot 一把）。`Process` 自己拿、持有到 `AfterTurnEnd` 回來；spool 重放先拿好再呼叫 `ProcessLocked`。`Process`／`ProcessFor` 有兩個分支不拿鎖：claude 的 permission notification（只讀 DB、呼叫 `ObservePermissionNotification`），以及 `ClaimCollisionCheck`（會呼叫判官、可能很久，不碰回合與 run）。同一則 claim 檢查由 spool 重放走 `ProcessLocked` 時是在鎖內執行（permission notification 在 `ProcessLocked` 裡不走它的專用分支）。
2. **主機 authority gate**（`HostFence`／`RunIfCurrent`）：只能在 bot 鎖內取；gate 內不得再取 bot 鎖，也不得重入同一把 gate。
3. **spool 目錄鎖**（`LockExclusive`）只在 `spoolreplay` 併檔時持有，併完即放，不跨 `ProcessLocked`。
4. **DB 寫交易**（單一寫者）：`CoreStore.Write` 的回呼裡只用傳入的 `q`，不得再呼叫 `Read`／`Write`、宿主介面或記憶體帳。
5. **記憶體帳的 mutex**（`compacting`、`sessionpaused`、`agybusy`、`agentrelay`、`cacheclock`、`stop.Service`）是葉鎖：持有時不呼叫外部。例外順序：`turnclose.InsertUserEcho` 在 DB 寫交易裡認領 `agentrelay`（交易 → 葉鎖，同 Rust），所以持有 `agentrelay` 的鎖時絕不可開交易。

`hookproc` 一次只持有一顆 bot 的鎖。`RelayAnnounce` 會改收件 bot 的訊息，但**不拿收件者的鎖**（同 Rust）：改寫帶 `relay_from IS NULL` 條件，拿第二把 bot 鎖反而會跟反向的 announce 互卡。`Host` 的方法幾乎都在 bot 鎖內被呼叫（`Interrupts` 的 `*Locked` 方法也是），實作端一律不得 `LockBot`（Go 的鎖不可重入）；`ScheduleFlushQueued`、`ScheduleCodexNoticeCapture`、`AfterAPIStopFailure`、`PokeResumeNudge`、`ScheduleDeferredPass` 必須只排程、不在呼叫端的 goroutine 裡等鎖。

### API 斷線續行提示與畫面錯誤擷取（#2447，`internal/lifecycle/apierrnudge`、`turnerror.Capture`）

| Rust | Go |
|---|---|
| `turn_error::capture`、`last_turn` | `turnerror.Capture`（宿主動作走 `turnerror.CaptureHost`：讀窗格、echo 文字、codex 部分回覆、claude／agy 撞限標記、清 agy busy、事件） |
| `api_error_nudge::{is_transient, summary, nudge_text, CRID_PREFIX, WAIT, CAPTURE_DELAYS}` | `apierrnudge.{IsTransient, Summary, NudgeText, CRIDPrefix, Wait, CaptureDelays}` |
| `api_error_nudge` 的 `armed`／`handled`／`pending` 全域表、`retain_bots`、`pending_capture`、`cancel` | `apierrnudge.State`（每個 `Service` 一份，葉鎖） |
| `after_stop_failure`、`capture_after_stop_failure`、`arm`、`schedule`、`verdict`、`check` | `apierrnudge.Service`；DB 讀取在 `Facts`，`Wire` 組裝 `turnerror.Capture`、`BotLock`、`Clock`、`QueueNudge` |

行為與 Rust 相同：標記、訊息、收回合在同一個寫交易，寫不進去整筆不留、下次再擷取；撞限標記失敗在交易提交與事件送出之後才回錯。`Wire` 送續行提示前沒有 conversation 就建一筆（`turnerror.EnsureConversation`，同 `db::conversation_id`），寄件者是 `agentrelay.DaemonSender`。

撞限標記與欠帳（`turnerror.Marker`）：

| Rust `turn_error` | Go |
|---|---|
| `mark_claude_limit_hit`、`mark_agy_limit_hit`、`mark_codex_limit_hit`（codex 與 grok） | `Marker.MarkClaudeLimitHit`、`MarkAgyLimitHit`、`MarkCodexLimitHit` |
| `record_{claude,agy,codex,grok}`、`agy_pool`、`codex_banner_until`、`claude_five_hour_exempt`、`claude_hit_is_fresh` | 同名未匯出方法；桶、保底時間、量表標滿用 `classify` 的同一份（`SaturateBucket`、`FallbackUntil`、`BannerBucket`、`AgyResetUntil`） |
| 欠帳表、`owed_limit_hit`、`owed_limit_hit_throttled` | `owedMarks`（每顆 `Marker` 一份，只在記憶體）、`Marker.OwedLimitHit`、`OwedLimitHitThrottled`（補寫失敗後 5 秒內不再補，判斷不變） |
| `runners/quota.rs` 的 `try_limit_hit_for_bot`、`limit_hits_for_bots`、`quota::running_model` | `runners/quota` 的 `TryLimitHitForBot`、`LimitHitsForBots`、`RunningModel`（`HoldDeps.Owed` 必填，不以「沒有欠帳」代替） |

寫入順序同 Rust：解出這顆 bot 的主機與身份的 key → 讀舊讀數 → 寫撞限 → `queue.Service.StampQueued` 蓋到它排著的每一則；任一步失敗就記成欠著並回錯。

接線（`cmd/agents-managerd-go/wire_lifecycle_turnerr.go`，`wireLifecycleTurnErr` 排在 `runners` 之後）：`c.lcErr.marks`（唯一的 `Marker`）、`c.lcErr.nudges`（唯一的 `apierrnudge.Service`）、`c.lcErr.hits`（`TryLimitHitForBot`、`LimitHitsForBots`，`c.run.quotaStore` 沒建時回 `PortUnavailable`）。

| Rust 呼叫端 | Go |
|---|---|
| `hookrecv` 的 `mark_claude_limit_hit`／`mark_agy_limit_hit`、`api_error_nudge::after_stop_failure` | observewire 的 `LimitHits`、`APIErrors` ← `c.lcErr.marks`、`c.lcErr.nudges` |
| `interrupt_grace::note_user_interrupt` 的 `api_error_nudge::cancel` | `c.lcRun.peers.CancelAPIErrorNudge` |
| bot 狀態投影的 `turn_error::kind_of` | `c.lcRun.peers.TurnErrorKind` |
| 派送閘讀 `try_limit_hit_for_bot` | `c.run.quotaStore` 有建時指派 `c.lcSend.peers.Quota` 的 `TryLimitHitForBot`、`RunningModel` |
| `arm_fallback` 到點後的 `turn_error::capture`＋`api_error_nudge::arm`（poller） | `c.lcErr.nudges.CaptureAfterFallback`（呼叫端須已握 bot 鎖）；Go 還沒有 fallback 計時器，待 poller 接 |
| poller 的 `mark_agy_limit_hit`／`mark_codex_limit_hit`、`screen` 的 `mark_codex_limit_hit` | `poller.FallbackHost`、usage notices 的 `Host` 由 `c.lcErr.marks` 提供，待 poller 接 |
| `lifecycle::retain_bot_state` 的 `api_error_nudge::retain_bots` | `c.lcErr.nudges.RetainBots`，待 `c.events.in.RetainBotState` 的實作呼叫 |

- 畫面錯誤擷取在讀畫面之前先核對 messages 服務與 `c.events.in.TurnChanged`，缺任一個就回 `PortUnavailable`，不會先把回合收成 failed 再發現事件送不出去。
- 新的一則 claude 撞限記下之後（同一則重讀不算），照 `low_priority_ops::on_claude_limit_hit` 的條件在背景送一次 `/low-priority`（`lpops.Ops.Press`，到期時間用這一則撞限的）。
- 背景的擷取重試與 30 秒等待用 daemon 的 lifetime，關機就放棄；等待只在記憶體，重啟後不重送。
- `State.Arm` 本身不看 bot 種類與錯誤是否暫時性，只能經 `Service.Arm` 呼叫。

已轉譯的 Rust 測試：`lifecycle_tests/api_error_nudge.rs` 四條（`wire_test.go`，真 DB），`lifecycle_tests/turn_error.rs` 裡直接呼叫 `capture` 的五條與 `last_turn` 同毫秒那條（`turnerror/capture_test.go`），`api_error_nudge` 的 `pure_tests` 兩條；`api_error_stop_failure_tests.rs` 見 `reports/go-p3-2447-hookrecv-test-mapping.tsv`。新增 Rust 無對應的守門：非本 run／未在跑／無窗格／讀不到畫面／沒有錯誤列／同一則已記，都不寫不送；只有 codex 抽部分回覆、已有回覆不補；撞限標記依 bot 種類；讀表失敗回錯、任一寫入失敗整筆不留也不送事件；擷取在鎖取不到或已被較新的 StopFailure 取代時立即停、不重試；等待到期前取消就不送。

## P3 額度 runner 純邏輯（P3-4k，`internal/runners/quota`）

本單只移植**不碰 App、DB、herdr、主機 fence** 的純邏輯；狀態與 I/O 的 runner 迴圈留待後續單（見「未移植」）。

| Rust（`daemon/src/runners/…`） | Go（`internal/runners/quota`） | 說明 |
|---|---|---|
| `reset_credit::Outcome`、`parse_outcome` | `Outcome`、`ParseOutcome` | 輸入為解碼後的 `map[string]any`，缺鍵或非字串一律錯誤 |
| `reset_credit::pick_credit` | `PickCredit` | 同分取第一個（對齊 Rust `min_by_key`）；無到期日、無法解析者排最後 |
| `reset_credit::new_idempotency_key` | `NewIdempotencyKey` | `crypto/rand` 16 位元組，32 個小寫 hex |
| `reset_credit::CONSUME_METHOD`、`RESUME_TEXT` | `CreditConsumeMethod`、`ResumeText` | |
| `reset_credit_expiry::due_credits` | `DueCredits` | 依 key 字典序走訪（對齊 `BTreeMap`），同一券 id 只回第一筆 |
| `reset_credit_expiry::label`、`message`、`event_key` | `creditLabel`、`CreditExpiryMessage`、`CreditExpiryEventKey` | 固定 UTC+8 |
| `reset_credit_expiry::tick` | `TickCreditExpiry` | 告警出口為消費端介面 `CreditExpiryAlerts`；去重由出口的 `INSERT OR IGNORE` 語意承擔 |
| `reset_credit_expiry::spawn_ticker` | `RunCreditExpiryTicker` | 注入 `ports.Clock`；先跑一輪再等 `every`（Rust `interval` 以上一輪開始計時，差距可忽略） |
| `agy_kickstart::{Mark, step, confirmed, after_confirm, lightest_flash, Miss, taipei, place, push_tag}` | `Mark`、`StepKickstart`、`ConfirmedReset`、`AfterConfirm`、`LightestFlash`、`Miss`、`KickTaipei`、`KickPlace`、`KickPushTag` | 常數 `KickTick`／`KickTimeout`／`KickGrace`／`KickRetry`／`KickMaxTry`／`KickKeep` |
| `agy_kickstart::{mark_of, first_mark}` | `MarkOf`、`FirstMark` | 只看第一列的 7d 重置；無法解析即無標記 |
| `claude_login_expiry::{parse_refresh_token_expires_at, expiry_stage, merge_expiries, expiries_from_cache, collect_local_accounts, build_remote_batch_script, parse_remote_batch_output}` | `ParseRefreshTokenExpiresAt`、`ExpiryStageOf`、`MergeExpiries`、`ExpiriesFromCache`、`CollectLocalAccounts`、`BuildRemoteBatchScript`、`ParseRemoteBatchOutput` | 遠端腳本逐位元組對齊 Rust（見「已知差異」第 1 點；位元組比對見下）；shell 引號用 `internal/hosts.SHQuote`，與 Rust `am_base::hosts::sh_quote` 一致（永遠單引號）；JSON 解碼走 `serdejson` |
| `quota_grok::{should_probe_grok, is_login_screen}` | `ShouldProbeGrok`、`IsGrokLoginScreen` | 登入畫面比對為 ASCII 小寫後子字串 |
| `quota_agy::{superseded_next, identity_fail_plan, starts_backoff, agy_identity_names}`、常數 | `SupersededNextStep`、`IdentityFailPlanOf`、`AgyStartsBackoff`、`AgyIdentityNames`、`Agy*` 常數 | |

測試對照（Rust → Go）：`reset_credit` 的 `outcomes_are_read_by_name_and_unknown_ones_are_errors`、`no_id_picks_the_soonest_available_credit_and_never_a_spent_one`、`idempotency_keys_differ_between_attempts` → `resetcredit_test.go` 同名；`reset_credit_expiry` 的 `only_credits_expiring_within_24h_are_due`、`stale_and_non_codex_readings_are_ignored_and_an_id_is_listed_once`、`message_names_the_credit_identity_and_how_to_use_it` → `resetcredit_expiry_test.go` 同名；`each_credit_is_pushed_once_even_across_ticks` 以假出口驗 tick 的去重契約（DB 版待 supervisor_inbox 地基）。`agy_kickstart` 的 `nothing_happens_before…` 至 `an_auth_failure_is_terminal…` 共 14 個純函式測試 → `agykickstart_test.go`（同名轉成 Go 命名）。`claude_login_expiry` 的 `parses_only_refresh_token…`、`stages_match…`、`remote_batch_output_handles_keep_set_and_none` → `claudeexpiry_test.go`；`mtime_unchanged_skips_reread…` 的純函式部分 → `TestCollectLocalAccountsRereadsOnlyWhenTheMtimeMoves`。`quota_agy` 的 `a_superseded_detection_*`、`a_real_failure_still_backs_off…`、`only_agy_identities_are_rechecked…` → `grok_agy_test.go`；`quota_grok_probe_tests` 的 `a_logged_out_grok…` 為 pane／DB 測試，未轉。

已知差異：
1. **遠端批次腳本的 python 分支（Rust 缺陷，issue #2477；Go 已修正，刻意與 Rust 不同）**：`build_remote_batch_script` 以 `\` 續行寫 Python 原始碼，Rust 續行會吃掉下一行的前導空白，`for` 迴圈本體不再縮排，`python3` 直接 `IndentationError`，之後的 `exit 0` 讓遠端回空輸出，`parse_remote_batch_output` 回 `None`。有 `python3` 的遠端主機讀不到到期日；只有沒有 python3 而有 jq 的主機會走 shell 分支。Go 端的 python 段改為縮排正確的程式（`claudeexpiry.go` 的 `remoteBatchBody`）；shell 段仍與 Rust 逐位元組相同。測試：`TestRustBatchPythonFailsWithAnIndentationError` 實跑 Rust 產出的腳本，確認它確實 `IndentationError`；`TestBatchScriptRunsUnderPython3AndYieldsSetNoneAndKeep` 以真 `sh`＋`python3` 跑 Go 腳本，驗 SET／NONE（無檔、無值）／KEEP 三種輸出經 `ParseRemoteBatchOutput` 的結果。Rust 端的修正另開 Rust 單（#2477）；Rust 修正後兩邊的 python 段應逐位元組一致，屆時 `TestRemoteBatchScriptMatchesTheRustSourceExceptThePythonIndentation` 可改回逐位元組比對。
2. 登入畫面與 Grok 的 `to_ascii_lowercase` 一致，只轉 ASCII 大寫。
3. 閏秒、西元萬年等現實不會出現的時間輸入不特別處理（`parseUTC` 取 `rstime` 的瞬時值）。

遠端批次腳本的比對：`claudeexpiry_script_test.go` 每次測試時直接讀 `daemon/src/runners/claude_login_expiry.rs` 的 `build_remote_batch_script`，抽出字面值（Rust 普通字串，`\` 續行吃掉後續空白、解碼 `\n` `\t` `\r` `\\` `\'` `\"` `\0`，遇到其他跳脫即失敗），並檢查函式形狀（`String::from("set --")`、`script.push('\n')`）；`sh_quote` 讀 `crates/am-base/src/hosts.rs` 的函式本體逐字比對。兩個 Rust 來源已登錄 `scripts/ci-rules.tsv`（go 觸發）。不另存快照。

未移植（後續單）：`quota.rs`（`refresh_codex*`、`spawn_codex_poller`；需 App、DB、hosts、herdr）、`quota_claude.rs`（`refresh_claude`、`force_probe`、probe 工作區，需 herdr probe 地基）、`quota_grok.rs` 的 `refresh_grok*` 與 `spawn_grok_poller`、`quota_agy.rs` 的 refresh／登出／backoff map／identity 探測（需 tools 偵測與 hosts fence）、`reset_credit::redeem`（需 `codex_rpc_in` 與 quota 刷新）、`reset_credit::held_codex_bots`（DB）、`claude_login_expiry::read_local_expiry` 與 `refresh_host*`（LocalFS／HostExec 與 fence）、`agy_kickstart` 的 DB（`claim`、`settle`、`prune`、`migrate`）與 `tick_host`／`run_one`、`login_assist`（需 lcaux 與 pane 讀取）、`identity_env`（待 `config.expand_home` 與 `tools.valid_env_name` 的共用版）。

### P3-4k 第二段：DB 與純判定（同套件）

| Rust | Go（`internal/runners/quota`） | 說明 |
|---|---|---|
| `agy_kickstart::load_row`、`claim`、`settle`、`prune` | `LoadKickRow`、`ClaimKickstart`、`SettleKickstart`、`PruneKickstarts`（`agykickstart_db.go`） | 經 `db.CoreStore` 的 `CoreConn` 寫讀；表 `agy_kickstarts` 已在 `fresh.sql`，不另 migrate；時間字串沿用 Rust 的毫秒 Z 格式（`rstime`） |
| `quota::bot_hosts` | `BotHosts`（`limits.go`） | 全部 bot 的主機，同 Rust 查詢（不過濾刪除） |
| `db::active_runs_by_bot` | `ActiveRunsByBot` | 基於 `db.AllActiveRuns`，每顆 bot 取第一筆（同 `or_insert`） |
| `quota::model_of_run` | `ModelOfRun` | 與 Rust 一致：run 的模型（即使是空白）優先，不回退到 bot 設定；空白結果為無 |
| `quota::pick_limit_hit` | `PickLimitHit` | 欠著的撞限優先；否則依 keys 順序取未過期且撞的桶管得到模型的撞限 |
| `quota::base_from_identities` | `BaseFromIdentities` | 身份表由呼叫端給（同主機讀一次） |

測試：`agykickstart_db_test.go` 轉譯 `the_claim_is_taken_once_and_a_terminal_row_cannot_be_claimed_again`（同名 Go 測試）；另補 prune（30 天界線）與 settle 寫入錯誤、缺列回 nil。`limits_test.go` 的 `ModelOfRun`、`PickLimitHit`、`BaseFromIdentities` 為 Go 新增單測（Rust 對應測試皆掛在 App 上，見下）。`limits_db_test.go` 驗 `BotHosts`。DB 測試用 `testdb.ShadowStore`。

第二段未做（下列依賴項為寫第二段時的狀態；已解鎖的部分見第三段）：

- `quota::limit_hits_for_bots`、`try_limit_hit_for_bot`、`next_reset_for_bot`、`clear_limit_hit_for_bot*`、`limit_cleared_since`：需要 **tools 偵測**（`identities_for_host_ref`、`billing_identity` 之 keys）與 `owed_limit_hit`（App 的 turn_error 欠單）。quota 模組的 Store 已可直接用（`Get`、`ClearLimitHit*`），缺的是身份來源與欠單來源。`quota.rs` 的 Rust 測試（`state_limit_hit_tests`、`a_model_bucket_hit_holds…` 等）都掛在 App 上，待這些地基補齊再轉。
- `quota::refresh_codex_from_panes`、`refresh_codex`、`refresh_codex_identities`、`spawn_codex_poller`：`refresh_codex_from_panes` 依賴 **hosts fence**（P3-0i 審查中）與 herdr `pane_read`（`ports.Herdr` 已有）；`refresh_codex` 依賴 tools 偵測與 `codex_rpc`／`codex_rpc_in`。Go 的 `quota.SetFenced`、`PaneWindowUsed`、`QuotaFromCodexStatus`、`SightingMap` 已在，待 fence 落地再接。
- `reset_credit_expiry::tick` 的 DB 版去重：寫入 `supervisor_inbox`（`INSERT OR IGNORE` 語意，`ops_alert` payload 組裝）依賴 **supervisor_inbox 寫入層**（P3-0m 進行中）。目前 Go 只有 `CreditExpiryAlerts` 介面與假出口測試。
- `reset_credit::redeem`、`held_codex_bots`、`annotate_held_bots`：`redeem` 依賴 `codex_rpc_in` 與 `refresh_codex`；`held_codex_bots` 是 DB 讀取，但接著的 `resume_held_bots` 依賴 lifecycle 的佇列喚醒，本段未接。
- `agy_kickstart::tick_host`、`run_one`、`attempt_once`、`store_reading`、`pane_kick`、`local_kick`、`announce_*`、`ARMED` 行程內 map：依賴 hosts fence、tools、`codex` 之外的 agy 探測與 webpush。
- `claude_login_expiry::read_local_expiry`、`refresh_host*`、`apply_host_expiry`：依賴 LocalFS／HostExec 與 fence。
- `login_assist`、`identity_env`：同第一段。

## P3 模型清單 runner（P3-4l，`internal/runners/runaux`）

套件名用 `runaux`（`aux` 是 Windows 保留字）。App 狀態不進 appstate：以消費端小介面表達（`HostTable`、`ToolLookup`、`KindPrefs`、`AgyPanePort`、`ClaudeModelsAPI`、`ClaudeKeySource`、`PushSink`），由接線單組裝。外部 I/O 一律走 `ports`（`HostExecPort`、`StdioSpawner`、`LocalFS`、`Clock`、`BgTasks`）。接線在 `wire_runners_models.go`、`wire_runners_push.go`：live 用 `hostexec.Stdio`（`runnerSpawn{c}`，codex 結構化歷史也用它）、`keyfile.Store` 與 `anthropic.ModelsClient`，其他模式一律拒絕；本機 codex RPC 的 20 秒上限含找執行檔的時間。JSON 走 `serdejson`，TOML 走 BurntSushi/toml，時間戳走 `db.Now`。

### 已移植（P3-4l-0、P3-4l-a、P3-4l-b、P3-4l-c、P3-4l-d）

| Rust 來源 | Go | 備註 |
|---|---|---|
| `am-base/src/models.rs`：`rpc_lines`、`find_response`、`codex_models_from_rpc`、`agy_model_allowed`、`agy_is_orchestrator`、`agy_models_from_text`／`_from_screen`、`agy_models_script`、`agy_static_models`、`remap_deprecated_model`、`canonical_model` | `models_parse.go` | 行為 1:1；`agy_models_from_text` 的預設排序與 Rust `sort_by_key` 穩定排序一致 |
| 同上：`grok_models_from_text`、`enrich_grok_models`、`grok_default_effort_from_config`、`codex_apply_identity_config` | `models_config.go` | `pointer` 只走物件鍵（清單的 `reasoning_efforts` 路徑沒有陣列索引） |
| 同上：`parse_claude_effort_settings`、`parse_claude_default_model`、`claude_*`（builtin、global、current id、override、account、alias）、`claude_static_models` | `claude_models.go` | `claude_effort_override` 依鍵排序走訪，大小寫不同的重複鍵結果固定 |
| 同上：`home_env_prefix`、`home_file_expr`、`optional_cat_script`、`CACHE_TTL`、`ModelsCache` | `shell.go`、`cache.go` | 快取時間走 `ports.Clock.Since` |
| `runners/models.rs`：`fetch`、`list`、identity home、codex RPC（本機 `StdioSpawner`、遠端 `HostExec`）、agy／grok／claude 分支、最後抓到檔（含 `ag0` 檔名遷移、他台借用） | `models.go`、`models_files.go` | agy pane 探測走 `AgyPanePort`；未接線時退回寫死清單 |
| `runners/models_refresh.rs`：退避、single-flight、限流、併發上限、逾時、卡住重排、`OnCacheMiss` | `models_refresh.go` | 排程用 `BgTasks`；時間用 `ports.Clock`（Mono） |
| `runners/new_models.rs`：`scan`、`absorb`、`notice`、codex 聯集、claude 分頁、`parse_page`、seen 檔、推播 | `new_models.go` | claude 分頁（`collectClaudePages`、`parseModelsPage`）；實際 HTTP 由 `anthropic.ModelsClient` 承接，金鑰由 `keyfile.Store` 讀取（組裝留給接線單） |
| `get_claude_page`（Anthropic `GET /v1/models`，`limit=1000`、`after_id`、`x-api-key`、`anthropic-version: 2023-06-01`、30 秒逾時） | `apibot/anthropic/models.go` `ModelsClient`（實作 `ClaudeModelsAPI`） | P3-4l-d。走 `ports.APIHTTPPort`，`RoundTrip` 本身不跟 redirect，3xx 回 `models API 回 HTTP <碼>`；非 2xx 只報狀態碼；傳輸錯誤只取 `url.Error` 內層，錯誤不含 URL 與金鑰 |
| `key_file::read_key`（`~` 展開、group／other 可讀就拒用、trim、空檔拒用） | `keyfile/keyfile.go` `Store`（實作 `ClaudeKeySource`） | P3-4l-d。key_file 地基，只讀不寫（寫入與 stage／publish 留到設定寫入單）。Windows 略過權限位元檢查（與 Rust `cfg(unix)` 同）。已知差異：開檔只一次（`OpenFollow`），權限用同一個 handle 的 Fstat 檢查（Rust 先 metadata 再讀，之間可被換檔，Go 消除這個 TOCTOU，比 Rust 嚴）；超過 1 MiB 回錯，不截斷（Rust 無上限；截斷會默默送出錯的 key）。`ports.FileStat` 因此新增 `Mode`（perm 位元） |
| `[claude_api]` 段（`enabled`、`key_file`、`endpoint`、`timeout_ms`） | `config/claude_api.go` `ClaudeAPICfg`、`ports.ClaudeAPIConfig`（`ConfigSnapshot.ClaudeAPI`） | P3-4l-d。只讀、預設值照 Rust；維持**啟動快照**（不熱重載，同 Judge），設定頁改了 key 路徑要重啟後 Go 才看得到。`[claude_api.api_bot]`、`groups`、`uses`、餘額與 admin key 等子表尚未移植 |
| `config::normalize_effort`（P3-4l-b 補入 `internal/config`） | `config/effort.go` `NormalizeEffort`、`EffortsForKind` | 同 Rust：trim、ASCII 小寫、依 kind 白名單驗；空值回 `""`（Rust 的 `None`）；清單含 API kind（`claude-api`、`openai-api`）；`claude` 強度清單改由 `EffortsForKind` 提供 |
| `model_effort_from_argv`、`fast_from_argv`、`grok_title_model_effort`、`grok_composer_fragment`、`grok_effort_from_screen` | `argv.go` | P3-4l-b。Go 沒有 `Option`：未知一律回空字串（`fast` 另回 `known`）；argv 掃描到 `--` 為止，與 Rust 同 |
| `agy_model_with_effort`、`agy_footer_is_orchestrator`、`agy_footer_model`、`agy_display_name_to_slug`、`agy_model_fallback` | `agy_model.go` | P3-4l-c。`agy_footer_*` 的 `─` 規則與尾端視窗（最多 3 行）照 Rust；`agy_model_fallback` 以 `[]Model` 傳入清單 |
| `am-config::expand_home`（Rust 的 `models.rs` 所用） | `config.ExpandHome`（共用版） | P3-4l-d。移除 `runaux` 內的同義副本；共用版也展開裸 `$HOME`，與 Rust 一致 |
| `hosts` 表（`HostTable` 所需的 fence、目前性、主機名） | `host_table.go` `AuthorityHostTable`，底層 `ports.HostAuthority`；`hostauth.Manager.Names()` | P3-4l-d。Fence 取不到或出錯視為沒有 fence；IsCurrent 出錯視為不是現行；Names 在 ctx 已取消時回空 |
| `tracing` 記錄（agy 探測失敗、模型清單刷新失敗、codex 單台跳過、Anthropic 金鑰缺漏、claude 抓取失敗） | `models.go`、`models_refresh.go`、`new_models.go`（`slog`） | P3-4l-d。等級與欄位照 Rust；金鑰缺漏只記一次（`sync.Once`） |
| `PushSink`（Rust `webpush::setting_enabled` 與 `send_plain`） | 直接由 `webpush.Service` 滿足（`SettingEnabled`、`SendPlain`），以測試內的編譯期斷言守住 | P3-4l-d。介面方法改名為 `SettingEnabled` 對齊；webpush 已於 #2453 合入 main |
| `setup/args.go` 的 `agyModelWithEffort`、`canonicalModel` 與 agy 模型規則副本 | 改呼叫 `runaux.AgyModelWithEffort`、`runaux.CanonicalModel` | P3-4l-d。setup 的副本已刪；`agyDefaultModel` 改用 `runaux.AgyDefaultModel` |

### 尚未移植（小型純函式，待地基）

- 測試 `a_hung_login_shell_probe_times_out_and_is_reaped` 已移植為 `TestAHungLoginShellProbeTimesOutAndIsReaped`（P3-4l-d）：以真實 `hostexec` 本機執行、假 login shell 取代 `$SHELL`，逾時後檢查行程已被收掉。
- 以下仍被擋，未移植：
  - Windows 分支（`windows_env::find`、`CREATE_NO_WINDOW` 旗標、`USERPROFILE`／`GROK_HOME`、Windows 本機讀檔、`save_last_known` 的 `cfg(windows)` 版）：本模組尚未接上這些分支（Go 在 Windows 的本機原子寫入與私有寫入已由 `internal/localfs` 提供，`windows_env` 對應 `internal/winenv`）。
  - 組裝與接線（建立 `Models`、`NewModelsScanner`，把 `AuthorityHostTable` 與 `webpush.Service` 接進 app）：屬接線單，依賴上面的 HTTP 與金鑰出口。

### 已知差異與地基缺口

- Windows 專用分支（`save_last_known` 的 `write_atomic`、本機讀檔、`windows_env`）本模組尚未接上；Windows 的原子私有寫入已由 `internal/localfs` 提供，`windows_env` 對應 `internal/winenv`。
- claude 強度清單改讀 `config.EffortsForKind("claude")`（P3-4l-b）。

### 測試對照

Rust 測試（`am-base` 的 `models.daemon-tests-tests.rs` 與 `runners/models.rs`、`models_refresh.rs`、`new_models.rs` 的 `#[cfg(test)]`）逐一轉譯到 `models_parse_test.go`、`models_test.go`、`models_refresh_test.go`、`new_models_test.go`。依賴 `testing::env` 或真實行程的 Rust 測試以 `fakes_test.go` 替代，行為斷言不變。Go 測試不讀 repo 內的 Rust 原始碼，因此 `scripts/ci-rules.tsv` 不需新增列。


## P3 排程帳本（`internal/schedules`，P3-5f 第一段）

對照 Rust `daemon/src/schedules/store.rs`，對照表見 `reports/go-p3-2459-test-mapping.tsv`。純排程計算（下一次觸發、時區、錯過補跑、時段與範圍）沿用 `internal/schedcore`（P2-1g）。

- 本段只有 store 層：排程與 occurrence 的 CRUD、`Settle`（queued 依綁定 turn 收斂為終態、unknown 同交易暫停排程）、`RetryAt`、`OccurrenceView`、手動執行冪等 key、`S<code_no>` 代號解析。
- 寫入一律經 `db.CoreStore.Write`（只接受影子寫池，禁區表守門不變）；讀取經 `Read`。Go 不做 schema migrate。
- 時間字串用 `rstime.ParseRFC3339`，重試截止以毫秒比較（對齊 chrono `timestamp_millis`）；JSON 快照用 `serdejson.MarshalSorted`。
- `Settle` 的模型分類是同步的 `schedcore.Model`（Rust 為 async）；行為不變，正式模型切換留段三。
- 段二（runner）：`Tick`、`Enqueue`（綁定 turn、等待原因、Bot 合格判定、到期合併、from_base 轉交 `Host.Dispatch`）、`EnqueueNow`、`Materialize`（slot 標籤、錯過不補跑）、`expireQueuedRetries`、`Settle` 後的通知轉移、`ShouldClearAfter`、`ClearBotAfter`（重啟經 `Host.RestartIdle`）、`WithdrawOpenTx`（停用、刪除共用）、`EligibleBot`、`IsBotUnavailableOverdue`、`BotUnavailableReason`。
- 外部依賴走 `schedules.Host` 消費端介面（bot 鎖、維護窗口、事件、prompt 文字、重啟、kick、flush、推播、from_base dispatch、背景 spawn、模型分類），由組裝端實作；測試用 `fakeHost` 記錄呼叫。
- 段三已移植 `api.go`（service 層）：create（指紋冪等、專屬 Bot 檢查）、view、list、patch（內容變動撤回排隊、停用）、delete（軟刪、撤回排隊）、run（手動與試跑、crid 重送回原筆、併入未結束 occurrence）、history、批次 rebind（整批交易原子，鎖依 bot id 排序）。`api_test.go` 16 條。
- Host 契約：`PaneText` 與 Rust `pane_text::for_pane` 一樣是純文字轉換，在 `EnqueueNow` 的 `store.Write` 交易內被呼叫（Rust 同樣在交易內取得 kind 後呼叫），實作不得讀寫 DB、不得取 bot 鎖、不得做 I/O。
- 重試時間比較（`next_retry_at` 與 now）用 `tsCmp`：兩邊都能 RFC3339 解析就比瞬時值，否則退回字串比較，對齊 Rust `db::cmp_ts`。
- 段五（審查第五輪）：Patch 的 from_base 拒絕條件對齊 Rust（只在 bot 換或 from_base 被設為 true 時回 501，既有 from_base 排程的停用與改名照常，並撤回排隊）；建單名稱長度用未 trim 字數，Patch 先 trim 再算（對齊 Rust）；spec_json 改 serdejson（不轉 `&<>`），避免同內容被判為有變；寫入的 bot 鎖改用 `appstate.Daemon().BotLocks`（全 daemon 共用，未來 queue/rewind 也必須用同一組）；撤回事件在放鎖後才發出；缺必填欄位回 422，JSON 語法錯回 400。目前 `openStore` 在非 shadow 的 daemon 會轉 Rust（db.SharedRW 不是 shadow handle，CoreStore 不接受），正式執行要等 shadow 路徑接上。
- 段五（同分支，審查修正）：`EnqueueNow` 與 `expireOne` 取得 bot 鎖後一律 `defer unlock()`（`sync.OnceFunc`，提早呼叫仍安全），PaneText 等 Host 呼叫 panic 時鎖一定釋放（`TestPanicInsideEnqueueReleasesTheBotLock`）。維護窗口、stopping、bot_busy 的等待原因改在鎖內交易寫入（對齊 Rust），`schedules_changed` 在交易後發出。
- Host 契約：`Dispatch(ctx, occurrenceID)` 的實作必須脫離呼叫端 ctx（用 `context.WithoutCancel` 或自己的背景 ctx），因為它會在 bot 鎖與交易之後才被呼叫，呼叫端 ctx 可能已結束；`Spawn` 同理。
- 段四（同分支）：指紋改 `serdejson.MarshalSorted`，以 Rust 產生的位元組 golden（`testdata/create_fp_rust.tsv`）比對；`PaneText` 改為 Go 的 `lifecycle/panetext`（對齊 Rust `pane_text`，Rust 測試逐條轉譯）；HTTP 寫入路由在 `internal/api/schedules`（群組 `schedules`，預設關）；讀取的 `GET /api/schedules/{id}` 與 `…/history` 仍由 c7 提供（dbview 形狀，未改）。
- 段四的佔位 host（`internal/api/schedules/host.go`、`unreadableWindow`）已由 #2535 刪除，改為下面「schedules 接線（W9）」的 `schedules.LiveHost`。
- base-snapshot（對照 Rust `schedules/base.rs`，`base.go`、`base_service.go`）：`schedules.BaseService` 實作 `BaseDispatcher`，負責基準讀取／鎖定／清除／重建（`GET|PUT|DELETE /api/bots/{id}/base-snapshot`、`POST …/build` 回 202，權限沿用 auth middleware 的 expert manager 例外）、`BuildTracker`（建立中計數、最近失敗、600 秒冷卻）、背景建立（每 bot 一把鎖、無 session 就 `StartBotWith` 取得、`base_snapshot_progress` building／ready／failed）與到點 fork 重啟（無基準→`base_building` 或冷卻內 `base_snapshot_create_failed`；本機 codex 對話檔缺失→`base_snapshot_rollout_missing`；忙碌→`bot_busy`；有 run 走 `RestartBotWith`＋`RequireIdle`，否則 `StartBotWith`，皆帶 `ForkSession`／`ForkSourceBot`；`not_idle`／`no_longer_idle` 延後，`base_fork_failed`／`agy_sqlite3_missing`／其他啟動錯誤依 Rust 分類；等新 run running 否則 `base_fork_exited`／`base_fork_timeout`；`Fail` 記 attempt、依額度重試或收成 failed）。lifecycle 只需 `BaseLifecycle`（`StartBotWith`、`RestartBotWith`）。`schedulesFrom` 的 `Base` 是 `*schedules.BaseService` 時 `wireSchedules` 以 `ConfigureWithBase` 接上 API 與路由；目前仍給 `BaseNotPorted`（缺 agy 綁 session），整個 schedules 群組留在 Rust。測試對照 Rust `schedules/tests.rs::from_base`（agy 六條留到階段測試）。
- agy 基準（`internal/agycopy`＋`schedules/base_agy.go`）：`agycopy.New(Deps{Store, Exec, Hosts, Identities})` 提供 `CloneConversation`（複製對話資料庫與 `brain/<id>/`、改 `cascade_id`、把複本記的工作目錄改成目前目錄；失敗時嘗試清理本次建立的資料）、`SweepCopies`（只刪 `agy_conversation_copies` 登記過且用不到的複本）；套件函式 `RecordCopy` 收呼叫端的交易、`IsSQLite3Missing` 判斷主機缺 sqlite3。腳本經 `ports.HostExecPort` 在 agy 那台跑（遠端 30 秒、寫回 SQL 120 秒、本機不限時）；套件不依賴 schedules，lifecycle start 的 `AgyClone` 可直接用。brain 目錄的複製要求來源與目的地都通過驗證，遇到異常就中止。清理確認完成後才撤銷複本登記，清理受阻的項目留待下次重試。鎖基準先複製，再在同一個交易裡 `RecordCopy`＋更新 `bot_base_snapshots`（#2232），鎖定、清除、分岔成功後背景清一次；`agy-copy-sweep` 迴圈啟動 60 秒後先跑、之後每 3600 秒，只在 `BaseService` 接上時登記。無 session 的 agy 先送種子訊息（240 秒上限）再綁對話（20 秒）。
- 接線要呼叫 `schedules.NewBaseService(store, lifecycle, AgyBase{Copies, Prompts, Sessions})`；`Missing()` 非空時 schedules 群組整組留在 Rust。`wire_schedules.go` 的 `scheduleBase` 已全部接上；`Sessions` 是 `scheduleAgySessions`（`transcript.Env.LoadAgy`，對照 `agy_session::load`，與子 agent 的 transcript 同步共用同一支）。
- 段三未完成：隨機區間（random window）的持久化抽籤；webpush 接線（`PushNotice`／`PushBotUnavailable` 的組裝端實作，去重已在 `webpush.claimSchedWaitNotified`）。

## P3 網頁推播（P3-5g，`internal/webpush`、`ports.PushHTTPClient`）

本單只有元件與可測 handler 函式，**沒有接任何正式 HTTP 路由或事件迴圈**。零外部加密依賴（Go 1.27 標準庫 `crypto/ecdh`、`crypto/ecdsa`、`crypto/hkdf`、`crypto/aes`、`crypto/cipher`）。

| Rust（`daemon/src/webpush.rs`） | Go（`internal/webpush`） | 備註 |
|---|---|---|
| `encrypt`、`vapid_header`、`load_or_create_key`、`public_key_b64`、`pick_subject`、`extract_reason`、`is_apple_endpoint` | `Encrypt`、`Decrypt`、`VAPIDHeader`、`VerifyVAPIDHeader`、`GenerateVAPIDKey`、`ParsePrivateKeyB64`、`PublicKeyB64`、`PickSubject`、`ExtractReason`、`IsAppleEndpoint` | `testdata/rust_interop.json` 由 Rust 實跑產出，驗證 Go 解密 Rust aes128gcm 密文、載入 Rust VAPID 私鑰公鑰一致、驗過 Rust ES256 raw `r\|\|s` 簽章，另以 RFC 8291 §5 標準向量逐位元組比對 |
| `write_private`、`vapid.json`、`push-subscriptions.json`、`push-settings.json`、`push-last-build`、`push-reset-seen.json` | `WritePrivate`、檔案讀寫全走 `ports.LocalFS.WriteFileAtomic`（`0o600`） | JSON 走 `internal/serdejson` |
| `reqwest::Client`＋`SENDER_OVERRIDE` | `ports.PushHTTPClient`（正式 `webpush.HTTPSender`；測試 `portstest.FakePushHTTPClient`） | 15s 逾時、404/410 剪除訂閱、其他錯誤保留並擷取短原因 |
| 4 把鎖 `FILE_LOCK`／`LAST_READ`／`SENT`／`PRESENCE` | `Service` 實例欄位 `fileMu`／`lastReadMu`／`sentMu`／`presenceMu` | 無全域 static；`fileMu` 在 HTTP 發送期間不持有；其餘三把皆葉鎖；所有鎖一律 `defer Unlock`；時間一律走 `ports.Clock` |
| `get_vapid_key`／`list`／`subscribe`／`unsubscribe`／`test_push`／`get_settings`／`put_settings`／`post_presence` | `Service.{GetVAPIDKey,ListSubscriptions,Subscribe,Unsubscribe,TestPush,GetSettings,PutSettings,PostPresence}` | 皆強制 `user_only`（非 User 回 `LcForbidden`），回傳 `map[string]any`＋`*ports.LcError` |
| `broadcast`／`broadcast_detail`／`on_bot_read`／`MainNotifier`／`IncidentNotifier`／`AuthQuotaNotifier`／`scan_reset_credits`／各 `spawn_*_push`／純格式化函式 | 同名方法與型別 | 未移植協作者（`read_marks::covers`、`judge::push_worth`、`message_translate`、`pending_question`／`blocked_reason`、`reset_offer_snooze`）以小介面注入 |

- **接線要求**：(1) 事件迴圈分派 `turn_updated` 給 `Service.HandleEvent` 時，每則 `turn_updated` 必須各自開 goroutine（走 `BgTasks.Go`），不可在事件迴圈內同步阻塞（`sendMain` 內含 `ReadDelay` 等待與上游推送）；(2) 注入的 `ports.Clock.Now()` 必須回傳**本機時區**（`time.Now()` 而非 `time.Now().UTC()`），對齊 Rust `chrono::Local::now()`（供 `formatResetWindow`／reset 通知日期判斷）。
- **已知差異（比 Rust 嚴）**：上游推送連線錯誤若為 `*url.Error`，只取 `ue.Err` 寫入 log 與 `TestPush` 的 `reasons`，不將訂閱 endpoint URL（含推送服務密鑰路徑）寫入 log 或回應。
- Rust 測試逐條對照見 `reports/go-p3-5g-test-mapping.tsv`。
### P3-4k 第三段：依賴已解鎖的部分（同套件，#2450）

依賴已合入 main：`supervisorinbox`（P3-0m）、`hostauth`（P3-0i）、`tools` 偵測快取。

| Rust | Go | 說明 |
|---|---|---|
| `reset_credit_expiry::tick` 的 `push_ops_alert` | `InboxCreditAlerts`（`resetcredit_expiry_db.go`） | 經 `supervisorinbox.PushOpsAlert` 寫 `supervisor_inbox`，以 event key 的 `INSERT OR IGNORE` 去重：跨 tick、跨重啟每張券只推一次。`TestEachCreditIsQueuedOnceInTheSupervisorInbox` 用真實 DB |
| `quota::identities_for_host_ref`（額度身份來源） | `tools.QuotaIdentities`（`internal/tools/quota_identities.go`） | 實作 `quota.Identities`：config 身份＋快取的 shell 身份（同 `identityForHostCached`）；`HostToolsDetected` 讀快取是否有該主機 |
| `quota::identity_for_run`（am-base） | `IdentityForRun` | run 的 `runtime_identity` 有列就以它為準（空白即無身份，不回退 bot）；否則 `bot.identity`；兩者都修剪空白 |
| `quota::billing_identity` | `BillingIdentity` | 讀 bot 的 active run 後套 `IdentityForRun` |
| `quota::keys_for_bot`（am-base） | `KeyForBot` | 單一 key：`QuotaBaseForHost` ＋ `QuotaKey` |
| `quota::next_reset_for_bot` 的純部分 | `NextResetForBot` | 經 `QuotaReader.Get` 取 five_hour／seven_day 中**未來**的最早重置；時間格式同 `iso_at`（毫秒 Z） |
| `quota::limit_cleared_since` | `LimitClearedSince`（runners，依 bot 取 key）＋ `quota.Store.LimitClearedSince` | 讀 store 的清除紀錄，`since` 嚴格晚於才算 |
| `Store::clear_limit_hit`（清除紀錄寫入） | 既有 `ClearLimitHit`、`ClearLimitHitIfOlderThan` | 已在，本段未改 |

測試：`resetcredit_expiry_db_test.go`、`limits_bot_test.go`（真實 DB 種子）、`tools/quota_identities_test.go`、`quota/store_cleared_test.go`。

第三段仍未做（擋在哪寫明）：

- `quota::try_limit_hit_for_bot`、`limit_hits_for_bots` 已移植（`TryLimitHitForBot`、`LimitHitsForBots`，欠帳來源是 `turnerror.Marker`，見「API 斷線續行提示與畫面錯誤擷取」）；`limit_hit_for_bot` 在 Rust 只剩測試用，不移植。
- `quota::clear_limit_hit_for_bot`、`clear_limit_hit_for_bot_if_older_than`：已於第四段移植（webpush 的 `ClearQuota` 已在）。
- `quota::refresh_codex_from_panes`：擋在 **codex 狀態列解析**（`codex_live::parse_status_quota`、`record_footer_from_screen`）尚未移植；herdr `pane_read` 的 session 來源（run 欄位）也待接。hosts fence（`hostauth`）已在。
- `quota::refresh_codex`、`refresh_codex_identities`、`spawn_codex_poller`：擋在 **codex RPC**（`runners::models::codex_rpc`／`codex_rpc_in`，`account/rateLimits/read`）Go 尚無。依指示應只做到介面，本段未加：沒有實作的介面只會是死碼，留待 RPC 單一起設計。
- `reset_credit_expiry::spawn_ticker` 的正式接線（以 `InboxCreditAlerts` 與 DB 快照啟動）：本段只提供元件，daemon 啟動路徑未接。

### P3-4k 第四段：清撞限、停工名單、Claude 到期日刷新（同套件）

| Rust | Go | 說明 |
|---|---|---|
| `quota::clear_limit_hit_for_bot` | `ClearLimitHitForBot`（`limits_clear.go`） | 讀主機與執行中身份（`BotHost`、`BillingIdentity`）→ `Store.ClearLimitHit` → webpush `ClearQuota(key)` → `judge.NoteCleared`，順序同 Rust；讀失敗回錯且什麼都不清 |
| `quota::clear_limit_hit_for_bot_if_older_than` | `ClearLimitHitForBotIfOlderThan` | 只有真的清掉才推播、通知 judge；回 `(bool, error)`，error 只代表清除前的讀取失敗 |
| `reset_credit::held_codex_bots` | `HeldCodexBots`（`resetcredit_held.go`）＋ `db.CodexBots` | `quota_hold` 排隊回合（DB）與行程內 `RecentlyHeld` 合併；已刪除的 bot 排除；讀取失敗的行為照 Rust（見已知差異），不回錯 |
| `claude_login_expiry::read_local_expiry` | `ReadLocalExpiry`（`claudeexpiry_local.go`） | 經 `ports.LocalFS.ReadFile`；非 UTF-8 視為無值（對齊 `read_to_string` 失敗） |
| `claude_login_expiry::refresh_host_if_due`、`refresh_host_on_probe`、`refresh_host`、`refresh_host_with_policy`、`apply_host_expiry`、`read_remote_accounts` | `LoginExpiry`（`claudeexpiry_refresh.go`）：`RefreshHostIfDue`、`RefreshHostOnProbe`、`RefreshHost`、`Expiries` | 主機快取與輪詢間隔（本機 55 秒、遠端 5 分）；fence 取得與 `IsCurrent` 檢查照 Rust 順序；本機用 `LocalFS.Stat` 的 mtime（納秒字串）與 `CollectLocalAccounts`；遠端用 `HostExecPort.Exec`（10 秒）＋ `BuildRemoteBatchScript`／`ParseRemoteBatchOutput`；到期推播 spawn／clear 每次套用（去重在 webpush）；狀態改變才發 `host_changed`，清除已消失帳號的推播 |

已知差異：

- `HeldCodexBots` 與 Rust 對齊（不回錯，實際會發生的 DB 讀取失敗）：`quota_hold` 查詢失敗時 `slog.Warn` 並退回只用行程內 `RecentlyHeld`；`bots` 查詢失敗（或整段讀取失敗）時 warn 並回空清單，與 Rust `unwrap_or_default` 相同，連行程內記憶的停工 bot 也不回。
- `ClearLimitHitForBot`、`ClearLimitHitForBotIfOlderThan` 對齊 Rust：judge `NoteCleared` 失敗時 `slog.Warn` 後仍回成功（Rust `note_cleared` 內部吞錯）；error 只代表清除前讀主機或身份失敗（此時什麼都沒清）。
- `LoginExpiry` 的依賴全部由組裝端注入：`ExpiryFences`（`hostauth.Manager` 的 `Fence`／`IsCurrent`／`Home`）、`HostChangedEmitter`、`LoginExpiryPush`（webpush）、`Dirs`（claude 身份目錄）、`Detected`（tools 偵測到的 `loginExpiresAt`）。組裝端尚未接上，故 `RefreshHost*` 目前沒有呼叫者。
- `host_changed` 的完整酬載（herdr 版本、tools／identities JSON、baseline、`claude_login_expires_at`）在 Go 尚未組裝；注入的 `HostChangedEmitter` 承擔這一段，未接前不得以 nil 代替。
- `invalidate_host`：已於第五段移植為 `LoginExpiry.InvalidateHost`（呼叫端尚無）。
- 以上函式目前只提供元件，尚未接到 daemon 啟動路徑或 runner 迴圈。

未移植（擋在哪寫明）：

- `held_codex_bots` 接 `annotate_held_bots`（額度格的 `held_bots`）與 `resume_held_bots`（佇列喚醒）：未接。
- `agy_kickstart::tick_host`、`run_one`、`attempt_once`：已於第五段移植（見下）。
- 測試對照：`reports/go-p3-4k-test-mapping.tsv`。

### P3-4k 第五段：agy 7d kick-start 執行（`agykickstart_run.go`，同套件）

第五段（#2450）把 `runners/agy_kickstart.rs` 的執行迴圈接到 Go：`TickHost`、`runOne`、`attemptOnce`、`storeReading`、`heldBots`、`pickModel`、`announceDone`、`announceFailed`，以及 `Tick`（先清理舊列再逐台主機跑）。純判定與 DB 已在前段（`StepKickstart`、`ClaimKickstart`…）。

| Rust | Go | 說明 |
|---|---|---|
| `tick_host` | `AgyKickstart.TickHost` | fence → 偏好（kind／身分停用、kick 停用）→ `CachedPath` → `Home` → 逐個 agy 身分：`IsCurrent`、登出即清 armed、`StepKickstart`、Idle／Arm／Attempt |
| `run_one` | `runOne` | `claim` 成功才嘗試；done → settle `done`、清 armed、通知；失敗 → `failed`（auth 或第 3 次）或 `pending`，只有 failed 才通知 |
| `attempt_once` | `attemptOnce` | 取 `host#agy` 探測鎖 → 探測 → `storeReading` → 確認重置 → 有 held 工作則 `FlushQueued` 並回 released，否則 kick（本機 `LocalKick`、遠端 `PaneKick`）→ 第二次探測（失敗忽略） |
| `store_reading`、`held_bots`、`pick_model` | 同名方法 | `held_bots` 讀 DB；`pick_model` 用 `runaux.CacheKey` 查 models 快取（與 Rust `models::cached` 相同的 key 格式），有 `-low` flash 取 low |
| `announce_done`、`announce_failed` | 同名方法 | 事件與推播文字照 Rust；`next_reset` 缺時為 nil |
| `Miss`／`Done` | `Miss`（實作 `error`）、`KickDone` | `missOf` 把 `ProbeFail` 轉為 Miss，同 Rust `From<ProbeFail>` |
| `invalidate_host`（claude 到期快取） | `LoginExpiry.InvalidateHost` | 刪除該主機快取（`checked` 與帳號快取） |

注入的小介面（組裝端實作，命名照 Rust 函式）：

- `HostFences`（與第四段共用）：`Fence`、`IsCurrent`、`Home`。
- `KickTools`：`CachedPath`（`tools::cached_path`）、`Identities`（`identities_for_host` 中的 agy 身分）、`LoggedOut`（`logged_in == Some(false)`）。
- `KickProbes`：`IdentityProbe`（`runners::quota_agy::identity_probe`，回 `ProbeFail` 或 `[]KeyedQuota`）、`LocalKick`、`PaneKick`（`quota_agy::kick_script_with_env`、`pane_kick_command`、`kick_outcome`，與 `quota_claude::run_marked_pane`）。
- `KickQuotas`：`Get`（讀取）、`SetFenced`（`quota::set_fenced`，fence 轉為 `qm.Fence{Host, Generation}`）。
- `KickNotifier`：`Emit`（`app.emit("agy_kickstart")`）、`Push`（`webpush::spawn_agy_kickstart_push`）、`FlushQueued`（`schedule_flush_queued`）。
  - 實作必須非阻塞：`Push` 與 `FlushQueued` 不得同步等待推播上游或 bot 鎖（Rust 以 `spawn` 推播；`attemptOnce` 在探測鎖內呼叫 `FlushQueued`）；`Emit` 只寫事件，不等 UI 消費。
- `ModelSnapshots`：models 快取的 `Get`（`runaux.ModelsCache` 已滿足）。
- `ProbeLocks`：`quota::probe_lock`（Go 尚無探測鎖表，由組裝端提供）。
- `KickStore`：`Read`／`Write`，`*db.CoreStore` 滿足。

已知差異（刻意與 Rust 不同）：

- 偏好讀取失敗時，Go 略過整台主機並 warn（fail closed）。Rust 的 `disabled_identities`、`agy_kickstart_disabled_identities` 失敗時退回空清單，等於把使用者停用的身分也拿去 kick。`kind_disabled` 失敗時 Rust 視為未停用。Go 改為不探測、不 kick，直到下一輪讀得到為止。
- `held_bots` 讀取失敗時與 Rust 相同：warn 並視為無 held 工作（照常 kick）。
- 偏好與 held 工作的過濾測試（第五段補測）：身分層級停用、`@default` 共用路徑（有獨立 HOME 的身分不受影響）、`kind_prefs` 整台停用、held 工作只在同主機同 quota key 才釋放、`Tick` 清除 30 天前的列。每條對應程式都做過移除驗證（拿掉檢查即紅）。

未移植（擋在哪寫明）：

- 注入的 `IdentityProbe`、`LocalKick`、`PaneKick` 的真實實作尚未存在：`identity_probe` 的 agy 探測與解析、`kick_script_with_env`、`pane_kick_command`、`kick_outcome`、`ProbeFail` 的產生、`run_marked_pane`。Go 目前只有 `tools.IdentityProbeSh`。
- 週期迴圈（Rust `spawn_agy_kickstart`，`background_loop::spawn_periodic`）與 `pollable_hosts` 的組裝端尚未接；`Tick` 只是函式。
- `identity_env`（quota_agy）已移植為 `identityEnv`（`agykickstart_run.go`，與 Rust 同樣過濾 `valid_env_name` 並展開 `~`）；Go 端 quota_agy 的其他部分仍未移植。
- 測試對照：Rust 的 `agy_kickstart.rs` 測試全部是純函式或 DB 測試（已在前段），`tick_host`、`run_one`、`attempt_once` 在 Rust 沒有執行層測試；Go 的執行層測試（`agykickstart_run_test.go`）為新增，對照表標為 go_only。

## P3 turn 狀態轉移與世代圍籬（P3-0o，`internal/lifecycle/{turnctl,fence}`）

只有元件，**沒有接任何路由**。佇列邊見 P3-2j。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `turn_controller::{complete_with_native_evidence, fail_with_native_evidence}` | `turnctl.{CompleteWithNativeEvidence, FailWithNativeEvidence}` | 要 `fence.Admitted`；只動還掛在那一代 run 上的回合；零值 `Admitted` 什麼都打不到 |
| `turn_controller::{complete_api_bot_on, fail_api_bot_on, abandon_api_run_turns_on}` | `turnctl.{CompleteAPIBotOn, FailAPIBotOn, AbandonAPIRunTurnsOn}` | |
| `turn_controller::{fail, set_status}`（pool 版） | 不另做 | 呼叫端用 `CoreStore.Write` 包 `FailOn`／`SetStatusOn` |
| `fence::{decide, classify, Ownership, Admitted}` | `fence.{Decide, Classify, Ownership, Admitted}` | 世代先後看 `rowid`；零值 `Ownership` 是 `Stale`（不放行） |

- 零值 `turnctl.Outcome` 是 `NotRun`，不是 `Applied`；回錯時一律回零值。
- 新 SQL 與圍籬理由字串由測試對 Rust 原始碼比對（忽略空白）。

## API bot 協定（P3-4a，`internal/apibot/core`）

本單只有協定型別與請求組裝，**沒有接任何路由或 runtime**。`config.APIBotModel`、`APIBotFableModel`、`APIBotModelSupported` 對照 `am_config::API_BOT_MODEL`、`API_BOT_FABLE_MODEL`、`api_bot_model_supported`。

| Rust 來源（`daemon/src/api_bot/protocol.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `Message`、`Response`、`ToolCall` | `Message`、`Response`、`ToolCall` | JSON 走 `serdejson`，`Content`／`Usage`／`Input` 為 `any`（對應 `serde_json::Value`）；欄位缺席報錯（與 serde 相同） |
| `Message` 的 `Debug`、`content_shape` | `Message.String`、`contentShape` | 只印 role 與形狀；字串 `rustStrDebug` 轉義對齊 Rust `str` 的 `Debug`（`"`、`\`、控制字元）；非 ASCII 的不可印字元不轉義（實際 `type` 名稱不會出現） |
| `Response` 的 `Debug` | `Response.String` | `usage` 永遠 `<redacted>` |
| `Options`、`Default`、`validate` | `Options`、`DefaultOptions`、`Options.Validate` | 錯誤訊息逐字相同 |
| `lower_effort_level` | `LowerEffortLevel` | ASCII 小寫化，不用 `strings.ToLower`（避免 Unicode 大小寫對應） |
| `ephemeral`、`mark_last_block` | `ephemeral`、`markLastBlock` | 只複製最後一個 block，不改呼叫端資料 |
| 三個 beta 常數、`beta_header`、`is_compact_request` | `ThinkingBindingBeta` 等、`BetaHeader`、`IsCompactRequest` | `trim` 對應 `strings.TrimSpace` |
| `prune_messages_for_compaction` | `PruneMessagesForCompaction` | 相同 |
| `request` | `Request`（回 `map[string]any`，經 `serdejson.MarshalSortedString` 輸出） | 鍵排序與 `serde_json::Value` 一致 |
| `ClientToolNames`、`Response::tools`／`tools_among` | `ClientToolNames`、`Response.Tools`／`ToolsAmong` | 驗證順序與錯誤訊息相同；`tools_among` 的 `allowed` 由呼叫端給 |

對照測試（`protocol_test.go`，Rust `protocol.rs` 的 `#[cfg(test)]` 逐一轉譯）：

| Rust 測試 | Go 測試 |
|---|---|
| `options_validation_handles_compact_at_input_tokens` | `TestOptionsValidationHandlesCompactAtInputTokens` |
| `context_management_included_only_when_compaction_or_clear_enabled` | `TestContextManagementIncludedOnlyWhenCompactionOrClearEnabled` |
| `thinking_blocks_before_compaction_are_stripped` | `TestThinkingBlocksBeforeCompactionAreStripped` |
| `prune_messages_keeps_only_latest_compaction_and_preserves_tool_pairs` | `TestPruneMessagesKeepsOnlyLatestCompactionAndPreservesToolPairs` |
| `one_hour_cache_ttl_marks_every_breakpoint_with_ttl_1h` | `TestOneHourCacheTTLMarksEveryBreakpointWithTTL1h` |
| `effort_levels_downgrade_correctly` | `TestEffortLevelsDowngradeCorrectly` |
| `web_tools_included_when_enabled` | `TestWebToolsIncludedWhenEnabled` |

另加 `protocol_shape_test.go`：Debug 形狀、`Response` 的 Debug 遮蔽、`Tools` 驗證拒絕案例（Rust 無對應測試）。

## API bot 收據（P3-4a，`internal/apibot/core` ＋ `internal/db/receipt.go`）

SQL 在 `internal/db/receipt.go`（逐字對齊 Rust 的 `owner_on` 與各查詢，只吃原始參數），型別、分支與驗證在 `internal/apibot/core/receipt.go`。寫入一律走 `CoreStore.Write`。測試 fixture 用 `testdb.ShadowStore`（`VACUUM INTO` 出影子檔再 `db.OpenShadowRW`）。尚未接任何 runtime 或路由。

| Rust 來源（`daemon/src/api_bot/receipt.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `MAX_TEXT_BYTES`、`MAX_BATCH`、`JoinOutcome` | `MaxTextBytes`、`MaxBatch`、`JoinOutcome` | 相同 |
| `Payload`（`visible`／`ended`／`text`／`outcome`）與 redacted `Debug` | `VisiblePayload`、`EndedPayload`、`Payload.String` | `Debug` 印 `text: "[redacted]"` |
| `Error`（Bounds／Invalid／Conflict／Storage） | `ReceiptError` 四個常數 | Storage 不帶資料庫錯誤字串 |
| `Saved`、`Disposition`、`State`、`Pending`、`Stored` | `Saved`、`Disposition`、`ReceiptState`、`Pending`、`Stored` | `Pending.String` 為 `<private>` |
| `save` | `Save` ＋ `db.ReceiptSave` | 先驗 generation／revision，再於同一寫入交易內 owner 守門、比對既有收據（相同→Existing，不同→Conflict）、插入 |
| `owner_on` | `db.receiptOwnerOn`（私有） | SQL 逐字相同；`ts_sql` 無 Go 對應，改用 `expires_at>?` 與其他 Go 查詢一致 |
| `mark_on` | `MarkOn` ＋ `db.ReceiptMark` | 只在 `state='pending'` 且欄位全符時改寫 |
| `matches_on` | `MatchesOn` ＋ `db.ReceiptMatches` | — |
| `fence_stale` | `FenceStale` ＋ `db.ReceiptFenceStale` | 交易內重查 pending 與 owner，不符才 Fenced |
| `load` | `Load` ＋ `db.ReceiptLoad` | 找不到回 `nil`；解碼失敗回 Invalid |
| `startup_page`／`StartupCursor` | `StartupPageOf`、`StartupCursor` ＋ `db.ReceiptStartupPage` | keyset 分頁；`limit` 超出 1..=64 回 Bounds |

對照測試（`receipt_test.go`，Rust `receipt_tests.rs` 的 `#[tokio::test]` 逐一轉譯）：

| Rust 測試 | Go 測試 |
|---|---|
| `receipt_visible_only_redacted_idempotent_and_conflict` | `TestReceiptVisibleOnlyRedactedIdempotentAndConflict` |
| `receipt_bounds_and_terminal_payload_contract` | `TestReceiptBoundsAndTerminalPayloadContract` |
| `receipt_owner_fences_reject_each_changed_dimension` | `TestReceiptOwnerFencesRejectEachChangedDimension` |
| `receipt_mark_cas_and_retention_preserve_ledger_and_owner` | `TestReceiptMarkCASAndRetentionPreserveLedgerAndOwner` |
| `receipt_stop_after_save_cannot_overwrite_or_revalidate_old_receipt` | `TestReceiptStopAfterSaveCannotOverwriteOrRevalidateOldReceipt` |
| `receipt_exact_load_and_pending_match_do_not_expose_or_confuse_owner` | `TestReceiptExactLoadAndPendingMatchDoNotExposeOrConfuseOwner` |

- 未轉譯的斷言：`receipt_visible_only…` 內「收據文字不出現在 `api::state_json`」。`state_json` 是 API 投影，尚未移植，待 P3-4n（`internal/api/core`）補上。
- `Rust` 的 `runner::final_text` 尚未移植；Go 測試直接用 `VisiblePayload` 傳入文字，不經過 `final_text`。

## API bot registry（P3-4a2，`internal/apibot/core/registry.go`）

| Rust 來源（`daemon/src/api_bot/registry.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `ApiBotRegistry`、`spawn_tracked`、`is_active` | `APIBotRegistry`、`SpawnTracked`、`IsActive` | 同一 run 已有回合時回 `AlreadyRunning`（帶既有 turn 的 SafeLabel）；登記在鎖內完成，runner 結束的移除必排在登記之後 |
| `cancel_and_join`、`stop_and_join_run`、`RunStopJoin` | `CancelAndJoin`、`StopAndJoinRun`、`RunStopJoin` | 鎖只用於查 slot，不跨等待 |
| `RunTicket`（`cancellation_token`、`join`） | `RunTicket`（`Cancel`、`Join`） | 丟棄 ticket 不取消 runner、不影響 supervision |
| `TurnOutcome`、`RegistryError` | `TurnOutcome`、`RegistryError`（同名 `Err*` 建構函式） | `TaskPanicked`、`ChannelClosedEarly`、`JoinFailed`、`NotFound`、`AlreadyRunning` 皆保留 |
| `wait_outcome`（watch channel） | `registryJoin`（done channel＋結果） | 結果在 close 前寫入；done 關閉但無結果時回 `ChannelClosedEarly` |

runner 結束有三條路徑，全部在同一個 `defer` 內執行：移除 slot（僅當 turn_id 相符）、呼叫派生的 cancel、再通知 join 者：

- 正常回傳：回傳值即結果。
- `panic`：`recover` 後只記一行 log（panic 值的型別，不記值），結果為 `TaskPanicked`。
- `runtime.Goexit`：deferred 仍執行，結果為 `JoinFailed`（對應 tokio 非 panic 的 `JoinError`）。若沒有這條路徑，`CancelAndJoin` 會永久阻塞。

接線約束：

- `StopAndJoinRun` 回 `NoLiveRunner` 只有在呼叫端持有共用 run admission gate 時才可信（同 Rust）；登記 slot 之前的 spawn 若不在 gate 內，可能尚未裝進 registry。Go 端 runtime 移植時必須在 gate 內呼叫。
- supervisor goroutine 為裸 `go`：registry 是任務的根，沒有 `BgTasks` 可掛；它自己負責 recover、Goexit 收尾與通知，不依賴外層。
- Go 無法丟棄阻塞中的 `CancelAndJoin`（Rust 的 future drop）；呼叫端取消語意未被測試覆蓋。
- shortcut：不移植 `IdentityMismatch`（由 runtime 產生，留給 runtime 移植）。

## P3-4b：api_bot Anthropic 傳輸（`internal/apibot/anthropic`，#2456）

- `sse.go`＝`sse.rs`、`http.go`＝`http.rs`、`anthropic.go`＝`anthropic.rs` 的 codec、選項轉換與錯誤分類。組裝結果以 `testdata/gen`（直接編 Rust `sse.rs`）產的 fixture 逐位元組比對。
- OpenAI（P3-4c）與 runner（P3-4e）共用的型別在 `apibot/core`：`provider.go`（`State`、`Codec`、`TurnOutput`、`SessionOptions`、`Transport`）、`transport.go`（`APIError`、`StreamProgress`、`PushTail`）。
- HTTP 走 `ports.APIHTTPPort`（單次 `RoundTrip`，因此不會跟隨 redirect）；正式實作共用 `core.NewLiveHTTP`，測試用 `portstest.FakeAPIHTTP`。
- `AnthropicProvider`（encode、報價、running cost、usage_problem）已在 P3-4e 續段移植（見該段）；`CompleteEncoded` 的 `Envelope` 介面由 `core.RequestEnvelope` 實作。`State` 的 checkpoint 序列化在 P3-4e。
- 與 Rust 的差異：
  - endpoint 一律只收官方 HTTPS 443，沒有 Rust 測試建置的 loopback 分支（測試注入假 port）；主機名須為小寫。
  - 上游錯誤的 kind／message／request-id 若回帶金鑰原文，另外整段遮掉。

## P3 supervisor 儲存層：supervisors 表（P3-3a，`internal/supervisor/store`、`internal/supervisor/persona`）

只移植 `supervisors` 表的讀寫與 `handoff` 摘要備註；`migrate`、`supervisor_inbox`、assignments、reviews、approvals、leases、incidents 分別歸 P4 schema 接手單與 P3-3a 後續單。Go 不寫正式庫，DB 寫入只走 `db.OpenShadowRW` 的 `CoreStore`。

| Rust（`am-supervisor/src/supervisor/store.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `get_or_init`、`Supervisor`、`wants_running` | `GetOrInit`、`Supervisor`、`WantsRunning` | 讀列用 `SELECT *`，依欄位名（`db` tag）對應，多餘欄位忽略（對應 sqlx `FromRow`） |
| `set_env`、`set_status`、`set_status_detail`、`set_quota_reset`、`set_last_notify` | `SetEnv`、`SetStatus`、`SetStatusDetail`、`SetQuotaReset`、`SetLastNotify` | 單句 UPDATE |
| `set_desired_running`、`set_watchdog`、`mark_watchdog_gave_up` | 同名 | 意圖寫不到列回錯誤（issue #84）；看門狗 SQL 逐字 |
| `set_persona`、`seed_persona_if_empty`、`seed_persona_from` | 同名 | 雜湊走 `persona.Hash`（fnv1a64，與 Rust 位元一致） |
| `set_active_model`、`bump_generation`、`clear_fallback_budget` | 同名 | 回傳 generation 走 `selectInt` |
| `set_summary`（含 `HANDOFF_NOTES_KEPT`） | `SetSummary`、`HandoffNotesKept` | 同一寫交易內更新版本、寫備註、修剪舊備註；備註寫失敗整筆回滾 |
| `supervisor::persona::hash` | `persona.Hash` | FNV-1a 64，位元一致 |
| `SUPERVISOR_ID`（`supervisor_inbox.rs`） | `store.SupervisorID` | 暫列於此，P3-0m 合併後改用共用常數 |
| `migrate`、`has_column`、`add_column_with_backfill` | 不移植 | P4 前由 schema 接手單處理（Go 不擁有 schema） |

3a-1 審查退回補列：

- `store_tests/persona_migration_tests.rs::first_upgrade_preserves_custom_bot_persona_and_embedded_baseline` → `TestFirstUpgradePreservesCustomBotPersonaAndEmbeddedBaseline`（`SeedPersonaFrom` 的 `legacy_bot` 來源、seed hash、已有自訂文字時拒絕覆寫）。Rust 原測試先呼叫 `migrate`，Go 端 schema 由 fresh 快照給定，不移植 migrate。
- `InboxEvent::to_json`（`store.rs:487`；審查寫成 `Supervisor::to_json`，但 `Supervisor` 沒有這支）：依賴 `supervisor_inbox` 的列與 `payload_json` 解碼，延後到 3a-4（inbox 讀取段），由 `supervisorinbox` 套件的列型別一併移植。測試的影子庫 helper `shadowStore` 放在套件內的 `_test.go`（守門禁止非測試的 `internal/testdb` 直接開 `OpenShadowRW`）。SQL 守門讀 `crates/am-supervisor/src/supervisor/store.rs` 的字面路徑（守門只認字面路徑）。

## P3 看門狗與健康判斷（P3-3c 段一至段三，`internal/supervisor/health`、`internal/supervisor/store`）

段一、段二只移植不碰 DB、App 的純邏輯，以及單調時鐘版的到期快取與 Detector。段三之一把 `supervisor_roles` 讀寫移到 `internal/supervisor/store/roles.go`（SQL 逐字守門 `TestRoleSQLMatchesTheRustRolesVerbatim`）；段三之二接上 `classify` 與看門狗 tick／start／report_gave_up。段三之三補上 DB 版 `role_state`（`ReadRoleState`）、`QueueHealthChange`（inbox 寫入以 `InboxWriter` 注入）、`Snapshot`（DB 計數＋注入的 App 來源）、incidents 的 `Observe`／`Sweep`／`SystemHealth`／`NoteBlind`，以及 incident 的 open／resolve（`incident_db.go`）。探針 SQL 集中在 `probes.go`，列與 WHERE 片段與 Rust 逐字比對（`TestIncidentAndProbeSQLMatchesTheRustStoreVerbatim`，欄位清單與 `SELECT *` 不同、以 `FROM` 後的子句比對）。

| Rust（`am-supervisor/src/supervisor/`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `watchdog::BACKOFF_SECS`、`backoff_secs`、`MAX_ATTEMPTS` | `BackoffSecs`、`MaxAttempts` | 30／60／120／300 後持平；負數當 0 |
| `watchdog::plan`、`plan_for`、`Plan` | `PlanManager`、`PlanFor`、`Plan`（`PlanIdle`／`PlanWaitSchedule`／`PlanWait`／`PlanStart`／`PlanGaveUp`） | `Plan::Wait{schedule}` 拆成兩個常數；`now_past` 由呼叫端注入 |
| `watchdog::DeadlineCache`（`Instant`） | `DeadlineCache`、`Past`、`Remember`、`Clear` | 截止點用 `ports.Clock.MonoNow()`（單調）記；牆鐘只把 DB 的 RFC3339 換成剩餘時間，牆鐘倒退不延長；同一 lane 且 `at` 相同才沿用快取；內建 mutex |
| `watchdog::iso_in` | `IsoIn(clock, secs)` | 時間來自 `ports.Clock`；格式與 `db.IsoIn` 相同 |
| `health::RoleState`、`REASON_*`、`is_unavailable`、`reason` | `RoleState`（`RoleKind`）、`ReasonNeedsLogin`、`ReasonWaitingQuota`、`ReasonNoRun`、`IsUnavailable()`、`UnavailableReason()` | 原因字串是 SPEC 合約，不改字 |
| `health::role_state` 的判斷順序 | `DecideRole(RoleEvidence)` | DB 讀取留給 store 層；這裡只收已讀出的證據（讀失敗 → unknown；順序與 Rust 相同） |
| `health::responder_severity` | `ResponderSeverity(ResponderView)` | JSON 欄位拆成 struct；缺 `status` 時呼叫端傳 `not_configured`；缺 `wake_pending` 視為 0；`BuildSnapshot` 讀 `wake_pending` 時接受 float64／int64／int／json.Number（`wakePendingCount`，status_json 以 UseNumber 解碼時不會被當 0） |
| `health::inbox_state`、`inbox_severity`、`manager_down` | `InboxState`、`InboxSeverity(manager, responder)`、私有 `managerDown` | 從 snapshot 取值的預設（缺 manager → `unknown`、缺 responder → `healthy`）由呼叫端決定 |
| `health::Debounce`（`observe`、`acknowledge`、`pending_event_key`） | `Debounce`、`NewDebounce(newID)`、`Observe`、`Acknowledge`、`PendingEventKey` | 事件 key 的 ID 由注入的 `newID` 產生，正式版傳 `db.NewULID` |
| `incidents::worst`、`SEVERITIES` | `Worst`、私有 severity 表 | 未知值 rank 為 0（同 Rust `unwrap_or(0)`）；平手保留第一個參數 |
| `roles::Role`、`as_str`、`parse` | `Role`（`RolePatrol`／`RoleResponder`）、`AsStr`、`ParseRole` | `parse` 先 trim，同 Rust |
| `roles::route`、`known_route`、`Route` | `RouteEvent(kind, payload, reviewRole)`、`Route{Role, Wake}` | payload 以 `map[string]any` 傳入；`needs_review != Some(false)`、`to_role`／`wake` 缺值的預設與 Rust 相同；`health_changed` 的 `unknown`／`healthy` 預設只在欄位缺或非字串時生效（空字串照 Rust 視為存在） |
| `incidents::Observation`、`Thresholds`、`Detector::plan_at`、`Probed` | `Observation`、`Key`、`Thresholds`、`NewThresholds`、`Detector.Plan`、`IncidentPlan`、`Probed` | 牆鐘秒與單調時鐘（`ports.MonoTime`）由呼叫端傳入；持續時間取兩者較大值，與 Rust 相同；`NoteOpenFailed`／`AcknowledgeOpen` 對應 `pending_opens` |
| `incidents::notifiable`、`stalled_cutoff`、`NEVER_STALLED_CUTOFF`、各 kind 常數 | `Notifiable`、`StalledCutoff`、`NeverStalledCutoff`、`Kind*`、`ClassifyFailureLimit`、`SpoolFoldStuckLimit`、`RoleUnavailableHoldSecs` | `StalledCutoff` 的上限為 `MaxInt64/1e9` 秒（約 292 年）。Rust 的 chrono 可算到約 ±26 萬年，兩者只在「超過 292 年」的門檻上不同（已知差異：現實設定不會落在該區間）。同樣在約 292 年以上的時間戳：`DeadlineCache` 的 `wallRemaining` 會溢位，`IsoIn` 的秒數超出範圍時回傳現在（段一二審查指出，依使用者裁示不擋實際不會出現的輸入） |
| `incidents::Thresholds::from_cfg` 的 `notify_max_attempts.max(1)` | `NewThresholds(…)` 內夾 `max(n, 1)` | 只保留夾值；讀設定檔的部分留給 config 層 |
| `roles::get`、`set_env`、`set_runtime`、`set_desired_running`、`set_status`、`set_status_detail`、`set_watchdog`、`mark_watchdog_gave_up`、`set_notify_next`、`record_wake`、`count_duplicate`、`count_merged`、`responder_configured`、`bot_for`、`role_of_bot`、`record` | `internal/supervisor/store/roles.go`（`GetRole`、`SetRole*`、`MarkRoleWatchdogGaveUp`、`RecordRoleWake`、`CountRoleDuplicate`、`CountRoleMerged`、`ResponderConfigured`、`BotForRole`、`RoleOfBot`、`RecordRole`） | SQL 逐字在 `roles_sql.go`，守門測試讀 `crates/am-supervisor/src/supervisor/roles.rs`（已登記 `scripts/ci-rules.tsv`，含 `go`）。`get`／`set_env`／`set_runtime`／`set_desired_running`／`record_wake`／`count_*` 先 `INSERT OR IGNORE`，其餘不補列，與 Rust 相同。刻意差異：`role_of_bot`（`RoleOfBot`）只讀不補列，Rust 經 `get_or_init`／`get` 會補預設的 `supervisors`、`supervisor_roles` 列；缺列等同預設（`bot_id` 為 NULL），判斷結果相同。shadow 重播 `quota_park` 因此從 Rust 基準拿掉這筆預設 responder 列再比對 |
| `roles::classify`、`repeats_recent_wake`、`repeat_backoff_kind` | `Classify(ctx, s)`、`repeatsRecentWake`、`repeatBackoffKind` | 路由沿用 `RouteEvent`；SQL 逐字守門 `TestClassifySQLMatchesTheRustRolesVerbatim`；逐筆由舊到新，前一筆寫完 `wake` 才查重複 |
| `watchdog::tick`、`start`、`report_gave_up_as` | `WatchdogTick`、`WatchdogRuntime`（`Clock`、`Deadlines`、`Liveness`、`StartManager`、`Emit`、`Push`、`Lock`）、`ReportGaveUp`、`GaveUpManager`／`GaveUpResponder` | 注入點：`Liveness` 讀失敗回 error（Rust 是 `runs`／`turns` 表不可讀）；`Push` 是 `supervisor_inbox` 寫入的注入點，因為 DB 層禁止 DDL，無法像 Rust 的 `make_table_unreadable` 製造表故障；`start` 以 `Lock` 包住。事件 key、kind、payload 字串與 Rust 相同 |

已轉譯測試：`supervisor_tests/watchdog.rs` 的純邏輯 8 條（含 `a_watchdog_deadline_remains_due_after_the_wall_clock_moves_back`）與 `supervisor_tests/health.rs` 的純測試 9 條（`the_unavailable_reasons_are_a_stable_contract`、`only_unavailable_is_grounds_for_reassigning`、`counters_do_not_make_events_only_state_does`、`a_health_transition_is_retried_until_its_inbox_write_succeeds`、`nothing_is_queued_while_the_manager_is_down…`、`a_responder_going_degraded_is_news…`、`a_responder_that_is_not_running…`、`a_responder_that_is_being_bypassed…`、`a_manager_that_was_never_up…`）。Go 另有 `TestTheWatchdogDeadlineFollowsThePortClock…`（以 `portstest.FakeClock` 驗證單調時鐘）、`TestDecideRoleReadsTheEvidenceInRustOrder`、`TestWorstKeepsUnknownAboveHealthyBelowDegraded`。

incidents 的純測試 16 條（`supervisor/incidents.rs` 的 `mod tests`）：`a_huge_stalled_threshold…`、`a_role_that_is_unavailable_for_two_ticks…`、`bot_stopped_threshold_keeps…`、`a_role_probe_that_could_not_run…`、`a_broken_patrol_is_never_told…`、`each_role_gets_its_own_incident_row`、`a_failing_classifier_opens…`、`a_blip_is_not_an_incident…`、`a_condition_that_clears…`、`bot_churn_produces_nothing`、`probes_that_already_tested_age…`、`a_probe_that_could_not_run_never_resolves…`、`a_blind_pass_does_not_reset…`、`the_broken_notification_channel…`、`a_zero_or_negative_notify_budget…`，以及 `Probed`。`roles` 的 `the_routing_table_sends_bot_business…`、`ops_alert_only_changes_recipient…`。`not_knowing_outranks_healthy…` 與 `worst` 同一組斷言，併入 `TestWorstKeepsUnknownAboveHealthyBelowDegraded`。

段三之二的 DB 測試（`daemon/src/supervisor_tests/watchdog.rs` 的 DB 部分）：`an_unreadable_liveness_is_not_an_outage` → `TestAnUnreadableLivenessIsNotAnOutage`（注入 liveness 錯誤）；`a_failed_inbox_write_is_retried_until_exactly_one_event_exists` → `TestAFailedInboxWriteIsRetriedUntilExactlyOneEventExists`（注入 `Push` 失敗）；`gave_up_event_key_kind_and_payload_snapshot` → `TestGaveUpEventKeyKindAndPayloadSnapshot`。另增 `TestFailedStartsOverTheStoreEndInGiveUpOnce`（五次自動啟動失敗後停止、只一則事件）與 `TestAStartThatSucceededAndThenDiedStillEndsInGiveUp`，以及 `TestClassifyRoutesAndRepeatBackoff`（同 kind／reason 的重複在 12 小時內 `wake=0`，新 reason 照常叫醒）。

注入點（App 狀態不在 Go 端，由組裝層提供）：`ObserveSources`（hosts、分類器連續失敗數、spool 停收表、shim 失敗表、守門待重啟清單、角色故障表）、`SnapshotSources`（supervisor status JSON、quota、due actions、release triage、timing、背景工作表）、`InboxWriter`（health_changed 的寫入）。incident 的通知不經注入點：`incident_db.go` 在開啟／關閉 incident 的同一個交易內直接呼叫 `supervisorinbox.PushInboxTx`，通知寫不進去時整筆一起回滾。

段三之三的 DB 測試：`role_state_reads_the_evidence…` → `TestRoleStateReadsTheEvidenceAndSaysUnknownWhenThereIsNone`；`role_state_also_reads_the_screen…` → `TestRoleStateAlsoReadsTheScreenConclusionsButAnEmptyTableIsNotAFault`（故障表以函式注入）；`a_failed_health_inbox_insert_retries_the_same_event_once` → `TestAFailedHealthInboxInsertRetriesTheSameEventOnce`（以 `InboxWriter` 注入失敗，取代 Rust 的 `CREATE TRIGGER`，DB 層禁止 DDL）；`an_incident_and_its_notification_land_together` → `TestAnIncidentAndItsNotificationLandTogether`（`healthShadowStoreSeeded` 的 seed 帶一條讓 `supervisor_inbox` 寫入失敗的 trigger，開 incident 失敗時不留 open 列、解除後重試只一則 `incident_opened`；關 incident 失敗時維持 open、解除後只一則 `incident_resolved`）；`ReadRoleState` 讀失敗回 unknown 三條：`TestRoleStateIsUnknownWhenTheRoleRecordCannotBeRead`、`TestRoleStateIsUnknownWhenTheBotLookupFails`、`TestRoleStateIsUnknownWhenTheActiveRunLookupFails`（以 SQL 寫入一個掃不進 struct 的值製造讀失敗；shadow 禁 DDL，改名表又會被 schema 守門判成 drift）；`the_classifier_incident_follows_the_consecutive_counter` → `TestTheClassifierIncidentFollowsTheConsecutiveCounter`；`a_stalled_approval_opens_an_incident_and_closes_when_someone_decides` → `TestAStalledApprovalOpensAnIncidentAndClosesWhenDecided`（裁示以 SQL 直接改狀態，`decide_approval` 尚未移植）；`a_whole_queue_that_ran_out_of_retries_is_one_incident_carrying_the_count` → `TestAWholeQueueThatRanOutOfRetriesIsOneIncidentCarryingTheCount`；`a_bots_last_run_is_found_by_insertion_order…` → `TestABotsLastRunIsFoundByInsertionOrderNotULIDWhenDecidingBotStopped`；`a_probe_that_cannot_run_makes_the_system_half_unknown…` → `TestAProbeThatCannotRunMakesTheSystemHalfUnknownNotHealthy`。Go 另加 `TestSnapshotCountsLiveBotsAndSeverityFromTheSources`（新增覆蓋，非 Rust 轉譯）。

段三之三的延後（有理由）：

- `a_stuck_remote_spool_…`、`a_host_whose_shims_could_not_be_refreshed…`、`a_remote_bot_waiting_for_a_restart…`：本文尚未讀，依 `ObserveSources` 的注入點補，下一段。
- `when_patrol_cannot_be_reached_the_responder_is_told`、`a_legacy_remote_entry_incident_is_closed_by_the_next_sweep`：待 `remote_entry` 探針與 bot_requests 移植。
- `a_request_queued_for_a_responder_that_never_started_shows_up_in_health`：需要 `bot_requests::intercept`，未移植。
- `role_faults.rs` 的 DB 測試（`configure`、`notify_stalling…`、`patrol_faults…`）：角色故障表仍在 App 記憶體，未移植為 Go 狀態。
- 原始碼掃描測試仍待寫入端 Go 化後補。

未移植（需要 store 或 App，後續段）：

- `roles.rs` 的 `migrate`（Go 不持有 schema，DDL 由 Rust 擁有到 P4）；`responder_bot`（需要 `db::bot`）、`due_for`、`list_for`、`mark_delivered`、`ack`（inbox 讀寫，屬 supervisorinbox 之後的段）。
- `watchdog::tick` 的 `manager_liveness` 由組裝端注入，實作是 `store.ManagerLiveness`（唯一一份，controller 與 supapi 共用，對照 `crates/am-supervisor/src/supervisor/mod.rs`）；`start_manager`（App 內的啟動流程）同樣由組裝端注入，尚未接線。
- `snapshot` 的 `status_json`、`quota_snapshot_json`、`due_actions_snapshot`、`release_triage_health`、`timing::snapshot`、背景工作的 `LocalAccountView`：由組裝端注入，Go 端未移植。
- `health::snapshot`、`queue_health_change`、`role_state`（DB 版）：對應 `role_state_reads_the_evidence…`、`role_state_also_reads_the_screen…`、`a_failed_health_inbox_insert…`、`a_request_queued_for_a_responder…`。
- 依 Rust 原始碼掃描的測試（`every_kind_written_to_the_inbox_has_its_own_routing_branch`、`the_owner_definition_lives_in_exactly_one_place`）：需要 `scripts/ci-rules.tsv` 登記來源檔，兩條都是待辦：寫入端 Go 化後補上 Go 原始碼掃描，並在 `scripts/ci-rules.tsv` 登記來源檔（尚未登記，目前沒有對應測試）。
- `incidents::the_remote_retry_schedule_is_minutes_not_seconds` 測的是 `shim_refresh::REMOTE_RETRY_WAITS`，不屬於本段；Go 對應是 `shimrefresh.RetryWaits`，測試還沒轉譯。

## P3 維護窗口、核准接手與閒置回收（P3-3d，`internal/supervisor/maint`、`internal/supervisor/idlesleep`）

維護窗口是 daemon 全域的入場閘門（派工、新 prompt、排隊 flush 三條都讀它），讀的是真的 supervisor store，讀不到一律 fail closed。閒置回收只在有正面證據時停 bot：鎖內重判、先寫標記再停、讀不到就不收。逐條測試對照在 `reports/go-p3-3d-test-mapping.tsv`（done 111、partial 10、owed 3）。

| Rust（`am-supervisor/src/supervisor/`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `maintenance::window_held`、`dispatch_paused`、`WindowHeld::refusal`、`WindowUnreadable::refusal` | `WindowHeldNow`、`DispatchPaused`、`HeldDetail`（409 `maintenance_window`）、`UnreadableDetail`（503 `maintenance_state_unavailable`）、`WindowPort`（實作 `ports.MaintenancePort`） | 三態：有窗口、沒有窗口、讀不到。讀租約出錯、列解不開（`fence` 非整數）、沒放掉卻沒有讀得懂的 `expires_at`（NULL 或不是時間）都回 unreadable；讀取恢復後重新判斷。409／503 的 body 與 Rust 原文一致，503 不帶 `held_by`／`expires_at` |
| `maintenance::release`、`release_restart_on_startup`、`window_closed` | `Release`、`ReleaseRestartOnStartup`、`WindowClosed` | token 驗證、強制釋放、核准標 consumed、窗口結束清 restart holds；`RacePoint("lease_release_after_mark", key)` 對應 Rust 的 race_point（key 為租約 token，無 token 時為 resource） |
| `maintenance::acquire`（含 `request_id` 重送） | `Deps.Acquire`、`AcquireRequest` | 先驗 `request_id`（空白、超過 200 字 → bad）、resource、commit（`ValidCommit`）與 restart 不得跳過 idle 檢查，再碰核准。重送只在 owner、核准、commit 與 `request_hash` 都相同且租約仍握著時回同一張租約（同 fence、同 token、不延長 `expires_at`）；別的或沒帶 `request_id` → `lease_held`；已還掉或過期 → `approval_already_used` |
| `maintenance::safety`、`escalation_for`、`held_leases`、`behind_code_commits`、`behind_escalates` | `Deps.Safety`、`Deps.EscalationFor`、`Deps.HeldLeases`、`BehindEscalates` | 升級（縮小封鎖面）條件與 Rust 相同：使用者按升級、等滿門檻，或線上 binary 落後 origin/main 至少 3 個**動到程式碼**的 commit（`ports.DeployBehindInfo.CodeCommits`，對應 `GET /api/deploy/status` 的 `code_commits`；總落後數 `Behind` 不算）。讀不到落後數時當 0、不升級；結果快取 60 秒 |
| `maintenance` 的常數與輔助（`RESOURCES`、`EXCLUSIVE`、`escalate_after_secs`、`valid_commit`、`lease_deadline`、`request_hash`、`exclude_from_quiet`） | `maintenance_helpers.go` | 常數以 `TestMaintenanceConstantsMatchTheRustSource` 讀 Rust 原始碼守門 |
| `nr_relay` 申請者身份 | `TryRequesterBotID` | 只認穩定 bot id（軟刪除不算），顯示名稱與 agent 名不是身份 |
| `failover` | `ResponderUnavailable`、`ShouldReassign`、`ReassignStaleApprovals`、`ReassignAfterSecs` | SQL 逐字守門 `TestReassignSQLMatchesTheRustFailoverVerbatim` |
| `cli_refresh` | `RefreshCLI`、`InstallExecutable`、`Status`、`RefreshWith`、`ConfiguredRoleDirs`、`ShortHash` | 以暫存檔加 rename 寫入，讀的一方只看得到完整、0755 的執行檔 |
| `idle_sleep`（`decide`、`candidates`、`sleep_one`、`wake`、`sweep`、`tick`） | `idlesleep.Decide`、`Deps.Candidates`、`Deps.Wake`／`WakeLocked`、`Deps.Tick`、`BackgroundProcs`、`ObserveStatus`／`RetainRuns`、`AllAsleep`／`AsleepJSON` | 跳過理由的順序與 code 逐字對齊；查詢 SQL 讀 Rust 原始碼守門；`AM_IDLE_SLEEP_MINUTES` 同 Rust |

### 已知差異

- **閒置 sweep 逾時或關機**：Rust 的 `select!` drop 掉 round future，round 立刻停止。Go 無法強停 goroutine，所以 `runSweepTask` 會先取消 round 的 context，再最多等 `sweepJoinLimit`（30 秒）讓它結束。guard 由跑 round 的 goroutine 結束時釋放，所以 round 不理取消時 guard 會一直握著，下一輪 sweep 不會與舊 round 重疊，代價是 sweep 暫停到舊 round 返回為止。
- **落後數快取**：Rust 在 `cfg(test)` 下固定回 0；Go 改由 `Deps.CodeCommits` 注入，未注入時讀 `HostProbes.DeployBehind` 並快取 60 秒。
- **讀不到的模擬方式**：shadow 寫池禁 DDL，無法像 Rust 的 `fault::break_lease_reads` 改表名。maint 以已取消的 ctx 讓讀租約失敗；idlesleep 以關閉 store 模擬「某張表讀不到」，粒度比 Rust 粗（兩張表分別壞掉的情境無法重現，對照表標 partial）。
- **`supervisorLock`**：Rust 用 `super::lock()`（supervisor 全域 async 鎖）；Go 目前是 `maint` 套件內的 `sync.Mutex`，只包住 acquire。其他 supervisor 寫入路徑接上 Go 後要改共用同一把鎖。

### 接線備註（尚未切）

- `HostProbes.DeployBehind` 目前只有 `portstest` 的假實作；正式版要讀 deploy status 並填 `CodeCommits`，沒接之前升級只看等待時間與使用者升級。
- `api/schedules` 的 `Maintenance()` 仍回固定 unreadable；正式組裝時換成 `maint.WindowPort{Store: …}`。`lifecycle/queue` 的 `Maintenance` 欄位也由組裝層注入同一個實作。
- idlesleep 的三條 owed（restart 清標記、prompt 進來時叫醒）等 lifecycle 的 restart／stop／prompt 接 `WakeLocked`；`events.handle_status` 先記狀態再寫的路徑等 events 單。
- `GET /api/supervisor/cli` 路由與 `cli_refresh` 的 API 接線待 API 單。

## P3 倒回（P3-5h，`internal/rewind` 錨點、`internal/runners/rewind`、`internal/api/rewind`）

先前文件沒有 rewind 段；本段是 P3-5h 移植時新增的。

| Rust 來源 | Go | 備註 |
|---|---|---|
| `am-base/src/rewind/agy.rs`（agy 選單的 Esc-Esc 驅動、輸入列判讀、附件列比對） | `internal/rewind/agy.go` | 絕不送 `/rewind`、不送 `ctrl+c`；選單則數必須等於 `expected` 才 Enter |
| `am-base/src/rewind/anchor.rs`（transcript 倒回點：找 leaf、判斷要不要補、unix 上 `O_NOFOLLOW` 加重驗、最多 3 次重試） | `internal/rewind/anchor.go`、`anchor_unix.go`、`anchor_other.go` | 非 unix 直接回錯，不寫檔 |
| `am-base/src/rewind.rs` 的 `drive` 與 `rewind_dropped` | `internal/rewind/driver.go`（既有）；新增 `Driver.BeforeRestore` | `BeforeRestore` 對應 Rust `race_point::hit("rewind_before_restore")`，正式路徑為 nil |
| `daemon/src/runners/rewind.rs`：`rewind_with`、`clear_composer`（claude／agy）、`busy_reason`、`next_in_context`、`agy_expected_matches`、`mark_rewound`、note 寫入、`messages_rewound` 事件、錨點記錄 | `internal/runners/rewind/runner.go` | 核心表走 `db.CoreStore`；鎖用 `ports.BotLock`；pane 由 `Deps.PaneFor` 注入 |
| `POST /api/bots/{id}/rewind`（`rewind` handler） | `internal/api/rewind/handler.go` | 未 `Configure` 前一律 `deps.Proxy`；群組預設關閉 |

### 接線與未接線

- 路由只掛在 shadow router，群組 `rewind`（`AM_GO_P2_GROUPS`）預設關閉；不切 7788。
- `internal/api/rewind` 的 `Configure` 尚未由 `cmd` 呼叫：Go 端還沒有「每個 run 解析 herdr pane」與共用 `BotLock` 實例的接線。在那之前 handler 一律轉給 Rust，行為與 Rust 相同。
- `lifecycle::native_resume_plan` 尚未移植；錨點的寫入時機（啟動前、CLI 已結束）待 resume 路徑補上，目前由 `AnchorEnsure` 直接呼叫。

### 測試

- Rust 測試全部列在 `reports/go-p3-2461-test-mapping.tsv`（112 筆）：已轉譯 107、改寫 2（`race_point`、`native_resume_plan` 的部分）、真機 3（`#[ignore]` 同義，Go 端 `t.Skip`）。
- 寫入型測試用 `testdb.ShadowStore`；日誌以 `slog` 文字輸出比對，草稿內容不得出現在 log（`composer_present`／`composer_chars` 只記存在與長度）。
- 測試用的假 TUI（`fake_tui_test.go`、`fake_agy_test.go`）在 `internal/runners/rewind` 與 `internal/rewind` 各有一份，因為 `internal/rewind` 的內部測試不能被其他套件引入；之後若要合併，須先把假 TUI 抽成不依賴 `rewind` 的獨立套件。
## P3 TUI 提示判斷（P3-2a，`internal/lifecycle/tuiprompts`）

對照來源 `crates/am-lifecycle/src/tui_prompts.rs`；逐測試對照見 `reports/go-p3-2a-test-mapping.tsv`。

| Rust 來源 | Go | 語意與轉譯範圍 |
|---|---|---|
| 行文字工具（`flatten`、`norm_line`、`menu_row`、`line_starts_with`、`is_solid_rule`、`is_agent_output_line`、`lines`） | `text.go`（私有） | 與 Rust `lines()`、`trim()`、`to_ascii_lowercase` 對齊；`composer.Lines` 承接換行切分 |
| `composer_is_idle`、`composer_region`、`dialog_view`、`composer_row_below`、`sits_on_empty_composer` | `composer.go`：`ComposerIsIdle`、`ComposerRegion`、`DialogView` | 游標與輸入框判斷；`ComposerRegion` 回傳 `[lo,hi)`，與 Rust `Range` 一致 |
| `feedback_survey_span`、`is_feedback_survey`、`stray_zero_under_survey`、`survey_span_where`、`survey_composer_is_idle` | `survey.go`：`FeedbackSurveySpan`、`IsFeedbackSurvey`、`StrayZeroUnderSurvey` | 問卷指紋的純判斷。問句、選項與輸入列的常數與 Rust 同值 |
| `survey_fingerprint`、`SurveyFingerprintState`、`daemon_dismisses_survey` | `survey.go`：`SurveyFingerprint`、`SurveyFingerprintState`、`DaemonDismissesSurvey` | 指紋只做純函式。`SurveyFingerprints` 狀態 trait 不在此單 |
| `dangerous_rm_prompt`（含 `DangerousRm` 結構） | `dangerous_rm.go`：`DangerousRmPrompt`、`DangerousRm` | 防誤刪框；`Command==""` 表示 Rust 的 `None`。2b 不再做 |
| `is_login_menu`、`screen_has_answerable_prompt`、`update_notice`、`is_switch_model_dialog`、`is_plan_approval_dialog`、`is_codex_model_migration_prompt`、`is_auto_mode_offer`、`auto_mode_offer_keys`、`awaits_menu_choice`、`cold resume`（`ColdResumeChoice`）、`is_held_message_prompt`、`held_message_prompt_start`、`is_session_paused_menu`、`permission_prompt`、`is_onboarding_theme`、`is_grok_trust_dialog`、`is_not_logged_in_reply`、`stuck_at_login` | `menus.go`（同名 Go 導出） | 選單、確認框、信任框、登入與未登入判斷。`login_problem_on_screen` 的純部分為 `LoginProblemOnScreen` |
| `shows_login_problem_with_reader`（async）| `login_probe.go`：`ShowsLoginProblem` | 經 `ports.RunPaneReader` 讀可見尾段 80 行；回傳 `(shows, known)` 對應 Rust `Option<bool>`，讀取失敗與無畫面皆為 unknown |
| `child_alerts` 相依的三段測試（`alertable_question`、`quote_lines`、`message_for`） | `lcaux.AlertableQuestion`、`lcaux.QuoteLines`、`lcaux.AlertMessageFor`（測試內 `alertClassifier` 把 tuiprompts 判斷接到 `AlertScreenClassifier`） | 測試端轉譯；生產端尚無接線（P3-2b 接線時再決定） |
| `screens` 模組常數（56 項） | `rustscreens_test.go` | 測試專用，以 `mustRustFixture` 讀 `crates/am-lifecycle/src/lifecycle/fixtures/*`；內嵌字串照 Rust 原樣。UPPER_SNAKE 改 lowerCamel，撞名加 `Dup` |

Go 測試讀的 Rust 檔（fixtures、`tui_prompts.rs` 本身）都在 `scripts/ci-rules.tsv` 的 `go` 觸發列內，`crates/am-lifecycle/src/tui_prompts.rs` 另列一行以 `daemon,go` 觸發。

延後（不在 P3-2a）：

- 問卷動作路徑（`current_survey_target`、`dismiss_agy_survey`、`warn_survey_give_up` 與 `SurveyFingerprints` 狀態 trait）：依裁示 B 歸 prompt／aux 單。
- `safety_recourse_picker_open`、`picker_open`：不在此檔，歸 codex live 判斷單。
- `claude_2_1_326_screens_classification_snapshots` 內的 `still_busy`、`awaits_input`（capture parser）：歸 capture 單。`box_state` 已由 `composer.BoxStateFor` 覆蓋並在 `TestClaude2326ScreenSnapshotsAnswerability` 斷言。
- `Cow::Borrowed` 斷言改為畫面未變的字串比對；Go 沒有等價的借用區分。


## P3 回合安全網（P3-2p，`internal/lifecycle/stuckturns` 等）

分段移植 `poller`、`observed_status`、`late_proof`、`stuck_turns`；`turn_controller`、`fence` 已在 P3-0o。`try_fallback` 在 `fallback.go`，卡住重送在 `stall.go`／`resend.go`，外部回合在 `external.go`，hookless 擷取在 `hookless_capture.go`。

### 畫面函式（`lifecycle/poller/screenfn.go`、`composer/holds.go`）

Rust 的 `poller` 畫面函式在 Go 為純函式，claude 專屬判斷走注入的 `ports.CaptureParser`（`nil` 時 claude 的 `LiveActivity`／`PaneStillBusy` 回「沒有」）。`Screens{Parser}` 實作 `poller.Screen`。

| Rust | Go |
|---|---|
| `live_reply`、`screen_reply`、`codex_partial_reply` | `LiveReply`、`ScreenReply`、`CodexPartialReply`（`ExtractReply` 回錯時退回 `CleanScreen`） |
| `strip_echoed_prompt`、`is_clipped_echo`、`is_shredded`、`is_tool_progress` | 同名駝峰 |
| `live_activity`、`live_alert`、`pane_still_busy`、`is_screen_busy`、`prompt_never_reached_screen` | 同名駝峰 |
| `composer_holds_prompt`、`is_our_folded_paste`、`typed_tail`、`rows_spell_text`（delivery） | `composer.HoldsPrompt`、`IsOurFoldedPaste`、`TypedTail`、`RowsSpellText`（放 composer，delivery 與 poller 都能用而不成環） |

claude 的 spinner／`extract_reply` 斷言（7 條）待 claude capture parser 實作後補測，見 `reports/go-p3-2c-test-mapping.tsv`。

### 選單收據與誤報 blocked（`lifecycle/observed/menu*.go`、`false_blocked.go`）

| Rust（`observed_status`） | Go（`*observed.Tracker`） | 說明 |
|---|---|---|
| `observe_menu`、`observe_permission_notification` | `ObserveMenu`、`ObservePermissionNotification` | 畫面有選單就以 CAS 寫 `blocked` 並留收據（`menu:<run>`）；連續兩次讀到畫面已清才以 CAS 改回 `unknown`。拿不到 bot 鎖時 permission 路徑回 `ErrPermissionObservationBusy` 讓 hook 重試 |
| `menu_owned`、`false_blocked_owned`、`other_menu_owner`、`eligible_menu_turn`、`reset_menu_clear_count` | `MenuOwned`、`FalseBlockedOwned`、私有同名 | |
| `settle_false_blocked`、`reblock_if_prompt`、`clears` | `SettleFalseBlocked`、`ReblockIfPrompt`、`Tracker.clear` | 兩次讀取且相隔至少 1 秒（`Clock` 計時）才改；`RetainMenuReceipts` 一併修剪 `clear` |
| `race_point("observed_menu_before_cas")` | `racepoint.Hit(ctx, PointMenuBeforeCAS, run)` | |

hookless：`is_hookless`、`truncate_hookless_reply` → `poller.IsHookless`、`TruncateHooklessReply`（`HooklessReplyMax`、`AdoptedCaptureDelay`）。

未接線：`runners/events` 的 `FalseBlocked` 尚未注入 `*observed.Tracker`；`remote_permission_notification_is_processed_once_from_inbox`、`prompt_submit_does_not_confirm_delivery` 隨接線補測。

### 段一：卡住回合收尾（`internal/lifecycle/stuckturns`）

| Rust | Go | 說明 |
|---|---|---|
| `stuck_turns::{observe, observe_at, idle_for, retain_runs}`、`idle_since` 表 | `IdleTimers.{Observe, IdleFor, RetainRuns}` | 時間走 `ports.MonoTime`；表由 `Service` 持有，組裝端只建一份 |
| `parse_idle_mins`、`idle_threshold`、`stuck_for`、`turn_age` | `ParseIdleMins`、`IdleThreshold`、`StuckFor`、`turnAge` | 讀不懂的送達時間回 `nil`，`StuckFor` 當 0（不收） |
| `sweep`、`sweep_at`、`sweep_with`、`hook_active_within`、`close_after_session_paused` | `Service.{Sweep, SweepAt, HookActiveWithin, CloseAfterSessionPaused}` | `SweepAt` 對每顆 bot 用 `TryLockBot`，鎖忙就跳過；`CloseAfterSessionPaused` 用 `LockBot` |
| `close_stuck`、`fail_never_sent`、`fail_unconfirmed`、`close_locked`、`compaction_only`、`proven_reply`、`logged_reply` | 同名（小寫） | 回合 CAS 與訊息寫入同一筆交易；事件在交易外送 |
| `claude_reply_after`、`codex_reply_after` | `ClaudeReplyAfter`、`CodexReplyAfter` | |
| `spawn_stuck_turn_sweeper`、`forget_ended_runs` | `Service.RunSweeper`、`forgetEndedRuns` | 每 60 秒：`SweepDeadPanes`→`Sweep`→`forgetEndedRuns`→`RevokeAllOrphanedQueuedTurns`→`SweepChildAlerts`→`SweepChildDone`；外部步驟收在 `Housekeeping` |

宿主動作收在 `stuckturns.Host`：`EmitTurn`、`EmitMessageAdded`、`FlushQueuedLocked`（**持有同一把 bot 鎖**時呼叫）、`LocalTranscriptAllowed`、`CodexExactReply`、`CodexHome`、`TurnEchoTexts`、`AgyHolds`（Rust `unsent_draft::read_screen`＋`agy_busy::should_hold`；讀不到畫面回錯＝這輪不收）、`BeforeIdleClose`（Rust `unsent_draft::before_idle_close`）。

鎖序：sweeper 不持任何鎖；`sweepOne` 取 bot 鎖後才讀 DB 與呼叫 `Host`，`IdleTimers` 的 mutex 是葉鎖（持有時不呼叫外部、不開交易）。`Host` 的實作在 bot 鎖內被呼叫，不得再 `LockBot`。

已知差異：Rust `proven_reply` 的主機讀不到錯誤測試用「改名 `projects` 表」製造；Go 的 shadow 連線不允許 DDL，改用 `TurnEchoTexts` 回錯驗同一條「讀不到證據就不收」路徑。交辦（`supervisor_assignments`）的 `awaiting_review` 銜接屬 supervisor，不在本段測試範圍。

### 段二：進度輪詢與計時器（`internal/lifecycle/poller`）

| Rust | Go | 說明 |
|---|---|---|
| `IDLE_POLLS`、`IDLE_POLLS_SILENT`、`idle_threshold`、`progress_backoff`、`progress_due`、`stall_deadline_secs`、`is_no_reply_notice`、`stall_reason`、`stall_hint_lines` | `pure.go` | 常數與純函式；`stall_deadline_secs` 的遠端加一輪 spool 掃描取 `hookrecv.ScanEvery` |
| `ProgressPollers`、`ProgressEmitted`、`StallTimers`、`FallbackTimers`（`App` 欄位） | `ProgressPollers`、`ProgressEmitted`、`TimerGens`（appstate，`StallTimers`／`FallbackTimers` 欄位沿用） | 組裝端各只建一份。`Generation` 自增，只有最新一代能完成或清除 |
| `arm_progress`、`still_ours`、`poll_unreadable`、`flush_progress` | `Service.ArmProgress`、`stillOurs`、`poll.unreadable`、`flush` | 畫面解析、觀測狀態、備援、額度擷取都收在 `Screen`／`Observed`／`Fallback`／`Effects` 介面，待 P3-2c 合併後接線 |

並發規則（與 Rust 逐點對照）：

- Rust 以 `JoinHandle::abort` 取代舊 poller：被取代的 poller 在任何 await 點直接消失，**不跑收尾**（不 `finish`、不補送最後一幀、不從登錄表移除自己）。Go 以每次 `ArmProgress` 新建的 context 取消舊的，`loop` 在 `ctx.Err() != nil` 時回傳 `false`、不進收尾；登錄表以世代號比對，舊 goroutine 就算醒來也刪不到新 poller 的登記。關機（`BgTasks` 的 life context）同樣不跑收尾，登記由 `context.AfterFunc` 清掉。
- 鎖序：bot 鎖（外）→ 葉鎖（`ProgressPollers`、`ProgressEmitted`、`GenTimers` 的 mutex；持有時不呼叫外部、不取 bot 鎖、不開交易）。`ArmProgress` 在取登錄鎖之前先做 `ClearTurnError`（對照 Rust 先 `turn_error::clear` 再鎖 `progress_pollers`）。`TryFallback`、`CaptureUsageNotices` 只在 bot 鎖內呼叫；介面實作不得再 `LockBot`。
- `ProgressEmitted.Allow` 判斷、記時、清過期在同一把鎖裡完成（Rust 是 flush 時持鎖判斷後放掉再 emit，Go 相同：emit 在鎖外）。
- 時間全走 `ports.Clock`（`Sleep`、`MonoNow`、`Since`），測試用 `FakeClock.Advance` 確定性推進，不靠真實等待。

已知差異：Rust `arm_progress` 的 `observed_status::Stamp` 在讀畫面**之前**抓取，Go 以 `Observed.Begin` 保留同一順序；`Begin` 回 `nil` 表示 `needed` 為假。`low_priority::observe_screen` 收在 `Effects.ObserveClaudeScreen`。`progress_poll_tests` 的 `a_prompt_less_external_turn…`、`a_fallback_that_cannot_read…` 依賴 `try_fallback`，標 DEFERRED。

### P3-2k 段一：delivery 型別、證據選擇與純函式（`internal/lifecycle/delivery`）

| Rust（`delivery.rs`） | Go | 說明 |
|---|---|---|
| `Delivered`、`DeliveryRecord`、`LogFormat`、`Proof`、`Submit`、`Plan` | `types.go` | `Delivered` 與 `queue.Delivered` 同形；段二把 `queue` 改成別名，不留兩份型別 |
| `echo_markers`、`provable_by_echo_row`、`echo_needle`、`echo_row_hits` | `echo.go` | 字元寬度上界、不可靠字元、換行規則逐字照搬 |
| `box_state`、`box_state_within`、`claude_open_choice_menu` | `boxstate.go` | `Recognizers.AgyBlockingDialog` 是接縫：agy 的 `blocking_dialog`（`agyscreen.BlockingDialog`）由組裝端注入 |
| `log_user_text`、`log_hits_since`、`transcript_len`、`same_session`、`SessionMatch` | `log.go` | 讀檔走 `ports.LocalFS`＋`transcriptread.ReadSince`；基準線縮小或無法讀＝錯誤，不是零 |
| `choose_proof`、`ProofInputs` | `proof.go` | 檔案存在判斷走 `LocalFS.Stat`；`ChooseProof` 的拒絕回 `*Delivered` |

鎖序：本段全是純函式與唯讀 I/O，不取任何鎖。後續段的 `type_text`／`press_submit` 在 bot 鎖外執行 pane 操作，composer busy fence 與 host generation 二次檢查（`RunIfCurrent`）在送鍵前、送鍵後各做一次。
已知差異：`SameSession` 以字串比對 transcript 路徑，Rust 以 `Path` 元件比對（`a//b`、`a/./b` 在 Rust 視為相同、Go 視為不同）；實際路徑皆由 daemon 自己寫入、格式一致，暫不正規化。`Recognizers.AgyBlockingDialog` 為 nil 時 agy 一律判 unready（fail-closed）。`ClaudeOpenChoiceMenu` 的框線只認 `─━`（delivery 包內 `isRuleRow`，對照 Rust `is_rule_row`），不用 `composer.IsRuleRow`。`should_repaste` 為 `ShouldRepaste`；`evidence`（delivery.rs:712）延後到後續段。
### P3-2k 段二 a：delivery 與 queue 型別合一、codex 畫面辨識

`queue.Delivered`／`DeliveredKind`／常數改為 `delivery` 的別名，`delivery.DeliveryRecord` 即 `stop.DeliveryRecord`，不留兩份型別。`codexscreens.go` 移植 `codex_banner::blocks_typing`、`codex_hook_review::review_open`、`codex_cwd_prompt::prompt_open`、`codex_has_queued_followup` 四個純辨識函式與對應 reason 常數，fixture 複製進 `testdata/`。`screen.CodexInlineBanner` 是 `codexInlineBanner` 的匯出包裝。
### P3-2k 段二 c：`Delivered` 零值

`DeliveredKind` 的零值是 `DeliveredNone`（不是 `Submitted`）：忘了填的 `Delivered{}` 記成 `unknown`、未驗證、可自動重送（等同 `Unproven`），不會被當成已送達。`queue` 的 flush 把它與 `Unproven` 同路（記 unknown、掛 late proof，不排 stall／progress）；`lateproof.Promote` 遇到它不動；`SendNowOutcome` 的 Unknown／NotSent 帶零值 `Delivered`，`Record()` 一律是 unknown。Rust 的 enum 沒有零值概念，這是 Go 專有的防線。

### P3-2k 段二 b：`composer_ready`、`plan_delivery` 與注入介面（`delivery/plan.go`、`services.go`）

`Services` 以小介面注入協作者，介面名照 Rust 函式名；任何一個為 nil 一律 fail-closed（`ComposerReady` 回 `composer_unreadable` 可重試、`PlanDelivery` 回 `host_unreadable` 可重試，一個鍵都不送）。

| 介面（`services.go`） | 對應 Rust | 將來實作 |
|---|---|---|
| `Pane`（`ReadStyled`、`PaneSize`、`AgentSessionBound`） | `read_composer`／`read_styled`、`pane_size`、`agent_prompt_usable` | 組裝端以 `ports.HerdrPort` 包裝（接線單） |
| `Host.PaneFor`、`PaneTypedMemo`、`PaneTyped`、`ProjectHostIsLocal`、`LocalTranscriptAllowed`、`CodexHome` | `client_for_run`、`pane_typed_memo`、`db::pane_typed`、`db::project`、`StuckTurnServices::local_transcript_allowed`、`codex_home` | 接線單（`stop` 已有 `LocalTranscriptAllowed`／`PaneTargetStale` 的實作可包） |
| `DeadPanes.PaneTargetStale` | `dead_panes::pane_target_stale` | 接線單（包 `stop` 的同名函式） |
| `AgyScreen.BlockingDialog` | `agy_screen::blocking_dialog`（`dialog.reason()`） | `agyscreen.BlockingDialog`（`Dialog.Reason()`） |
| `AgyInsertGate.Refuses` | `agy_insert::refuses` | P3-2k 後續（`agy_insert` 其餘段） |
| `ClaudeResumeMenu.AcceptIfShown` | `claude_resume_menu::accept_if_shown` | P3-2l |
| `CodexCwdPrompt.AnswerIfShown` | `codex_cwd_prompt::answer_if_shown` | P3-2l 之後的 codex 單（按鍵＋兩次讀畫面比對） |
| `CodexNotices.ObserveHookReview`、`ObserveBanner` | `observe_codex_hook_review`、`codex_banner::observe`（含通知與 push） | `internal/lifecycle/codexnotice.Service` |

時間走 `ports.Clock`（unreadable 重讀 1.6 秒、每 200 毫秒一次）。Rust `pane_settle` 的測試縮短在 Go 由測試時鐘取代。`PlanDelivery` 回 `(Plan, *Delivered)`：拒絕時 `Plan` 為零值（`Kind` 為 `PlanNone`，不是 `PlanAgentPrompt`，呼叫端誤用也不會送出）。Rust 的 anyhow 錯誤路徑在該函式內不存在，Go 不回 error。
Rust 對應的整合測試在 `lifecycle_tests/delivery.rs`（24 條，標 DEFERRED 到 `deliver_prompt` 段）；本段測試為 Go 自寫（fake 介面），涵蓋 nil fail-closed、各 NotAttempted 原因、AgentPrompt 與 Type 分流、transcript 路徑被拒後退回回音列、unreadable 重讀。

### P3-2k 段三：送字（`delivery/send.go`、`paste.go`）

`type_text`／`press_submit`／`confirm_submitted`／`prepare_delivery`／`execute_delivery`／`deliver_prompt`／`submit_landed`／`SentProof`／`evidence` 與缺頭偵測（`paste_check`）。agy 問卷、快捷鍵說明與多餘的 0 由 `internal/agyscreen` 的 `FeedbackSurveyOpen`（呼叫 `FeedbackSurveySpan`）、`ShortcutsHelpOpen`、`StrayZeroAfter` 判斷（對照 `agy_screen.rs`），送字與插話共用同一份。pane 的寫入走 `Typist`（含 host generation 的 `Current`）。協作者同樣由 `Services` 注入：

| 介面 | 對應 Rust | nil 時 |
|---|---|---|
| `Marker` | `remember_pane_typed`＋`db::set_pane_typed` | `pane_typed_unwritable`，不打字 |
| `Guard` | `prompt::final_agent_prompt_guard`（P3-2l） | `host_unreadable`，不送 `agent.prompt` |
| `AgyState` | `agy_insert::{refuse_before_typing, is_inserting, screen_refusal}` | agy 不打字 |
| `Late` | `late_proof::{clear, note, persist_pending}` | 不留 late proof |
| `History` | `codex_history_mark`／`codex_prompt_landed` | 只用 rollout 與畫面證據 |
| `Store` | `db::run`（`same_session`） | transcript 證據視為讀不到 |

已知差異：未移植 `unsent_draft::diagnose_box_once`（只做診斷記錄）。`DismissCodexCompletion` 按 Escape 後的判斷匯出為 `CodexDraftReadyAfterEscape`（對照 Rust 檔內測試 `codex_escape_requires_both_a_closed_menu_and_the_same_draft`）。鎖序：本段不取鎖，呼叫端持 bot 鎖。

尚未移植：`agy_insert` 其餘、組裝端接線（各介面實作、2p `late_proof` 的 `Host.Evidence`）、2p 非阻擋三項。

### P3-2k 段四：輸入框草稿（`internal/lifecycle/composerdraft`）

| Rust（`composer_draft.rs`） | Go | 說明 |
|---|---|---|
| `actions`、`shown`、`draft_token`、`same_draft`、`draft_fields`、`full_fields`、`pane_of` | `Actions`、`Shown`、`DraftToken`、`sameDraft`、`DraftFields`、`FullFields`、`PaneOf` | token 位元組與 Rust 相同（前綴＋三段 u64 BE 長度） |
| `blocking_dialog`、`codex_model_migration::Dialog::of` | `Service.BlockingDialog`、`CodexDialog` | `prompt::agent_prompt_dialog_reason` 經 `Dialogs` 注入（P3-2l 的 `Guards.AgentPromptDialogReason`）；nil 時一律當對話框（fail-closed） |
| `snapshot`、`read_draft`、`same_snapshot`、`composer_frame`、`with_draft`、`clear`、`refusal`、`unreadable` | `Snapshot`、`ReadDraft`、`SameSnapshot`、`frameOf`、`WithDraft`、`Clear`、`Refusal`、`Unreadable` | `WithDraft` 回新錯誤，不改原 `LcError.Body` |
| `planned_authority_matches`、`draft_proof`、`confirm`、`own_entry`、`new_user_entries` | `PlannedAuthorityMatches`、`DraftProof`、`Confirm`、`ownEntry`、`newUserEntries` | |
| `record_exact_text`、`clear_proof_checkpoint`、`proof_checkpoint`、`retry_exact_text` | 同名匯出 | checkpoint JSON 鍵排序與 serde_json 相同 |

pane 走 `Pane`（`ReadSnapshot` 要回 pane／source／format，styled 讀不到時退回 plain 由實作負責，對照 `read_styled_snapshot`）。race point（`draft_before_clear_key`、`draft_after_clear_key`）以 `Service.OnRace` 注入，正式為 nil。

`submit`／`submit_locked`／`submit_gates`／`withdraw_unsubmitted` 在 P3-2k 段六組裝到 `internal/lifecycle/prompt/draftsubmit.go`：`Orchestrator.SubmitGates`（建議下一句也用）、`DraftSubmitter.{Submit, SubmitLocked}`；`SubmitDraftError.EnterMayHaveBeenSent` 對應 Rust 的 `NoKeySent`／`EnterMayHaveBeenSent`。`DraftSubmitDeps` 注入 `composerdraft.Service`（`Store`、`Files`、`Clock`、`Host` 缺一 `NewDraftSubmitter` 回 `ErrMissingDeps`）、把 `prompt.Client` 轉成 `composerdraft.Pane` 的 `DraftPanes`（組裝端提供，含 pane 寬度與 revision），以及 `PaneTypedMemo`。race point `draft_before_turn_tx`／`draft_before_enter`／`draft_after_enter` 走 `Service.OnRace`。

### P3-2k 段五：agy 插話（`internal/lifecycle/agyinsert/insert.go`）

| Rust（`agy_insert.rs`） | Go | 說明 |
|---|---|---|
| `inserting`／`Inserting`、`is_inserting`、`refuses`、`at_rest`、`screen_refusal`、`refuse_before_typing` | `Inserter.{begin, IsInserting, Refuses, atRest, ScreenRefusal, RefuseBeforeTyping}` | 實作 `delivery.AgyInsertState` 與 `delivery.AgyInsertGate` |
| `worked_since`、`quiet_since`、`unchanged`、`admit`、`typed_by_the_user` | 同名私有方法 | SQL 逐字 |
| `insert`、`recover`、`absorb`、`already_inserted` | `Insert`、`Recover`、`absorb`、`AlreadyInserted` | 對應 `queue.Gates.{AgyInsert, AgyRecover}` 與 P3-2l `prompt.AgyInsert` |
| `codex_steer::{load, open_pending, record_delivery, forget_pending, text_hash, delivery_of}`（agy 用到的部分） | `loadSteer`、`Insert` 內 SQL、`forgetPending`、`TextHash`、`DeliveryOf` | 只用 DB 帳，不含 codex steer 的記憶體 memo；reply quote 先經 `messages.ParseReplyQuote` 再以 serdejson 依欄位順序輸出 |
| `agy_screen::foreground_busy` | `agyscreen.ForegroundBusy` | |

注入：`Busy`（`WaitingReportedAt` 由組裝端包 `agybusy.Tracker.WaitingOnBackground` 取 `ReportedAt`；agyinsert 不 import agybusy，因 agybusy 測試已 import agyinsert）、`Host`（collect hooks、bot host、`agy_session::last_write`、`pane_ready_for_prompt`、`client_for_run`、herdr `pane_get` 的 idle／done、`deliver_queued_prompt`、`herdr::never_applied`、狀態／訊息／回合／resync 事件、flush 重試排程）、`AgyDialog`（`agy_screen::blocking_dialog`，Go 尚未移植，nil 時 `NewInserter` 拒絕）。race point 以 `Deps.OnRace` 注入。

`agy_screen::blocking_dialog`（`agyscreen.BlockingDialog`）、`agy_session::last_write`（`c.agyLastWrite`）由組裝端提供；lifecycle_tests/agy_insert.rs 中需要 queue flush＋hookproc＋statusLine 端到端的 24 條延後到組裝後轉譯。
SQL 字串逐字與 `store.rs` 一致，由 `TestSQLMatchesTheRustStoreVerbatim` 讀 Rust 原始碼比對（`scripts/ci-rules.tsv` 該列已加 `go`）。Rust 的 8 個 supervisors 單測轉譯（`store_tests/tests_crate_only.rs`：`the_row_is_created_once…`、`an_intent_write…`、`the_watchdog_reports…`、`switching_bumps…`、`the_last_wake_up…`、`a_stored_persona…`、`every_summary_is_kept…`、`a_failed_handoff_note…`），另加 2 個 Go 測試（備註修剪、SQL 守門）。測試的影子庫 helper `shadowStore` 放在套件內的 `_test.go`（守門禁止非測試的 `internal/testdb` 直接開 `OpenShadowRW`）。SQL 守門讀 `crates/am-supervisor/src/supervisor/store.rs` 的字面路徑（守門只認字面路徑）。

## P3 交辦狀態機（P3-3a-3 地基，`internal/supervisor/assignmentstate`）

| Rust（`am-supervisor/src/supervisor/assignment_state.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `TERMINAL`、`IN_FLIGHT`、`ALL`、`is_terminal`、`allowed`、`sources_for` | `Terminal`、`InFlight`、`All`、`IsTerminal`、`Allowed`、`SourcesFor` | 合法轉移表一字不差，守衛來源從表算出 |
| `AssignmentState`（`as_str`、`parse`、`Display`、`is_terminal`） | `State`、`Parse`、`String`、`IsTerminal` | 線上格式字串一致，不認得的字串回 false |
| `Outcome`（Applied／Raced／Missing） | `Outcome`＋`Result`（`Now`） | 轉移沒發生時講得出原因 |
| `set_status_on` | `SetStatusOn` | 非法邊回錯誤、CAS 失敗回 Raced、不存在回 Missing；SQL 逐字守門 |
| `guard_ddl`、`install_guard`、`set_status`（tests-only） | 不移植 | trigger 屬 schema，歸 P4 schema 接手；`set_status` 只是測試用包裝 |

shortcut: 轉移表與 `set_status_on` 只在 Go 內提供；整句 UPDATE 的轉移見 P3-3a-4 段。

## P3 supervisor 請求與交辦的建立與列表（P3-3a-3，`internal/supervisor/store`）

| Rust（`am-supervisor/src/supervisor/store.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `upsert_request` | `UpsertRequest` | 同一 `source_key` 回同一筆；空白 key 視為沒有 key（與 Rust `filter(!trim().is_empty())` 同） |
| `requests` | `Requests`（`Request`） | 最新在前、有上限 |
| `insert_assignment_linked`（`insert_assignment` 測試夾具同） | `InsertAssignmentLinked`（`NewAssignment`） | 寫入後以 `supervisorinbox.AssignmentByCRID` 讀回；重複 `client_request_id` 由唯一索引擋下 |
| `set_turn_error` | `SetTurnError` | 單句 UPDATE |
| `list_assignments_page`、`StatusFilter`（`parse`） | `ListAssignmentsPage`、`StatusFilter`、`ParseStatusFilter` | 游標 `(created_at, id)`；`open`／單一狀態在 SQL 篩；不認得的狀態回 `false`（不靜靜回空清單） |
| `list_assignments`、`list_assignments_with_open` | `ListAssignments`、`ListAssignmentsWithOpen` | 一頁加上頁外未結案，依 `(created_at, id)` 排序 |
| `open_assignments` | `OpenAssignments` | 寫入順序（`rowid`） |

`SELECT *` 在 Go 端展開成 `supervisorinbox.AssignmentColumns`（與 P3-0m 同一欄位序，`ScanAssignment` 已由同一套件導出）；SQL 模板仍逐字守門，展開只替換 `SELECT *` 這一處。

shortcut: settle、park、resume、review、followup 等整句 UPDATE 與 CAS 轉移尚未移植（3a-3 下一段）；`supervisor.SupervisorID` 改為 `supervisorinbox.SupervisorID`。
### #2536 建議下一句（prompt suggestion）

| Rust | Go | 說明 |
|---|---|---|
| `am-base::prompt_suggestion`（記憶帳 `of`／`set`／`forget`／`retain_runs`、投影 `json`、`observe_with_ports`、`observe_sweep`） | `internal/promptsuggestion`：`Store`、`Observer.{Observe, ObserveSweep}` | 不存 DB：run id → 文字的記憶帳；只在 `agent_status == "idle"` 時投影（`Store.PromptSuggestion` 滿足 `lcaux.RunOverlayProvider` 的同名方法）；內容變了才 `BotStatusChanged` |
| `runners::prompt_suggestion::on_idle`（1.5／3.5／7／14 秒補讀） | `Observer.OnIdle`、`Observer.Forget` | 滿足 `runners/events.PromptSuggestions`；看到建議或不再 idle 就停 |
| `lifecycle::suggestion::accept` | `prompt.SuggestionAcceptor.Accept` | 握 bot 鎖；Tab 前走 `Orchestrator.SubmitGates`，再查 run 對得上、`idle`、畫面上的建議（去空白比對）；Tab 後最多讀兩次；`same_sentence` 逐字（ASCII 接縫補一個空白）；Enter 走 `DraftSubmitter.SubmitLocked`；`NoKeySent` 且沒有回合時以 `composerdraft.Service.Clear` 補 ctrl+c 還原並標 `suggestion_restored` |

注入：`SuggestionDeps{Store, Events}`（記憶帳與 bot_status 推送）；樣式讀走 `prompt.Client.ReadStyled`（`delivery.ScanSource`／`DeliverScanLines`）；Tab 與 ctrl+c 走 `DraftPanes` 給的 pane。race point `suggestion_before_tab` 走 `Service.OnRace`。

與 composer_draft 的關係：接受建議就是「Tab 之後送出框裡那段」，冪等（同 `client_request_id` 回原筆）、撤回、送達簿記都沿用 `SubmitLocked`；Tab 之後框裡是別的字一律不碰（`draft_changed`）。

尚未移植：HTTP `POST /bots/{id}/suggestion/accept` 與 30 秒巡邏呼叫 `ObserveSweep`（接線單）；`claude_live::parse`（suggestion_list 測試的那一條斷言待其移植）。

### 段三：observed_status 非畫面部分（`internal/lifecycle/observed`）

| Rust | Go | 說明 |
|---|---|---|
| `Stamp`、`Owned`、`receipt`／`forget`／`needed` | `stamp`、`owner`、`Tracker.receipt／forget／Needed` | 登記表是 `Tracker.mu` 保護的葉鎖；key 與 Rust 相同（run id、`menu:`、`fblocked:`、`stale-working:`） |
| `observe`、`finish` | `Tracker.Observe`、`Tracker.Finish` | bot 鎖 → `Host.RunIfCurrent` → 單一 `Store.Write`；poller 走 `BeginPoll`／`ObservePoll`（token 含 `stamp` 與讀畫面前解析的 client） |
| `claude_idle_evidence`、`idle_seen_before` | `ClaudeIdleEvidence`、`idleSeenBefore` | 時間走 `Clock.MonoNow`；`menu()` 直接用 `tuiprompts` |
| `settle_stale_working`、`working_since`、`recent_main_precompact`、`idle_receipt_state`、`claude_working_report` | 同名 Go 函式 | SQL 逐字保留；`settle` 用 `TryLockBot` |
| `retain_menu_receipts` | `RetainMenuReceipts` | |

`Screen` 介面（`IsScreenBusy`、`StillBusy`、`PaneAwaitsInput`、`ComposerVisible`、`ComposerStatusRows`、`ActiveStatusRow`）待 #2467／claude capture parser 接線；`Host` 的 `ClientFor`、`RunIfCurrent`、`BotStatusChanged`、`ScheduleFlushQueued`、`KnownBackgroundJobs` 為 Rust `LcHost` 已有方法。`INTERRUPT_NOTE` 以 `Deps.Interrupt` 注入，避免依賴 `stop`。

未移植：`observe_menu`、`observe_permission_notification`、`settle_false_blocked`、`reblock_if_prompt`（需 claude capture parser 與 `BlockedReason` 狀態）；`late_proof`（需 `delivery.Proof`，P3-2k 未合）。

### 段四：late_proof（`internal/lifecycle/lateproof`）

| Rust | Go | 說明 |
|---|---|---|
| `Pending`、`PendingRegistry`（上限 256、認領期限 60 秒、`bind_turn`／`take_for_turn`） | `Pending`、`registry` | Rust 是全進程 static，Go 是每個 `Service` 一份（測試不再需要 thread_local） |
| `note`、`clear`、`arm`、`arm_after_owed_write`、`sweep_at` | `Service.Note／Clear／Arm／ArmAfterOwedWrite／SweepAt` | 登記表由 `Service.mu` 保護，是葉鎖：持有時不碰 DB、不取 bot 鎖 |
| `persist_pending_at`、`recover_at_startup_at`、`prune_durable`、`trim_durable`、`load_pending_for_owed` | `PersistPendingAt`、`RecoverAtStartupAt`、`restoreOwedFromDurableAt` | SQL 逐字保留；`late_proof_pending` 讀寫走 `Store.Write`／`Read` |
| `look`、`promote`、`watch` | `Look`、`Promote`、`Watch` | `Look` 只讀；`Promote` 是 `in_flight AND unknown` 的 CAS；`Clock.Sleep` 驅動 60 次檢查，ctx 取消（關機）時直接結束、durable 列留給下次開機接回 |

`Host` 介面（`ClientFor`、`Evidence`、`BoxEmpty`、`HasHookActivity`、`IsScreenBusy`、`EmitTurn`、`ArmStall`、`ArmProgress`）把 delivery 段二（`evidence`、`read_composer`、`typed_tail`）與 poller 的 `has_hook_activity`／`arm_stall` 留給組裝端接線；`Look` 的證據判斷、`SameSession` 已走 `delivery` 套件。
## config.toml 寫入（P3-5a，`internal/config/store.go`、`owned.go`、`internal/tomltext`）

- 讀取：`Store.Get`＝Rust `ConfigStore::get`（記憶體那份，手改檔案看不到）。`Store.Fresh`＝各 `*_fresh`：檔案內容變了就重讀，只換 `[build]`、`[agents]`、`[updates]`、`[quota]`、`[openai_api]`、`[claude_api]` 的 `enabled`／`uses`／`groups`、`[changelog_translate]` 的 `enabled`／`model`／`effort`／`max_per_hour`；空檔、讀不了、解析失敗保留舊值並記一次 WARN。其餘區段要等重啟或下一次 API 寫入（寫入前整份重讀）。Rust 沒有檔案 watcher，Go 也沒有。

- **擁有範圍（欄位級）**：`owned.go` 的 `Owned`。`[server]` 只認 `listen`、`external_access`、`herdr_session`、`data_dir`、`push_subject`；`[[hosts]]` 只認 Go `HostCfg` 的八個鍵；`[[identities]]` 只認 `name`、`kind`、`host`、`env`、`args`，`identities.env` 的子鍵全部屬於 Go。`[agents]` 認 `model_mode`、`instructions_file`、`user_time_zone`、`fleet_operators`、`projects`（子鍵全認；單一字串／陣列照該 key 在原檔的型別保留，搬家改路徑不變型別）；`[updates]` 認 `auto`；`[codex]` 認 `instant_interrupt`、`stop_hook`；`[claude]` 認 `exclude_dynamic_system_prompt`；`[judge]` 認全部八個鍵；`[release_triage]` 認 `publish`、`gh_bin`、`repo`、`project_ids`。這六段照 Rust `skip_serializing_if`：回到預設就整段拿掉；非預設時沒有個別省略規則的欄位全部寫出（例：只手寫 `[judge] model` 的檔，Go 寫入任何鍵時會補齊 `[judge]` 其餘預設值，與 Rust 相同），`[agents]` 一律寫 `model_mode`。`[[projects]]`／`[[projects.bots]]` 見下方 P3-5l 一節。`[build]`、`[build.remote]` 認全部鍵，`[[build.remote.hosts]]` 認十二個鍵；這段照 Rust 一律寫出，檔裡沒有就補上預設。hosts 列沒有 `id`／`name`／`label` 可認，每次寫入都整列重寫，列裡的註解與未知鍵會掉，與 Rust 相同。其餘一律不動。
- `[claude_api]`（含 `uses`、`groups`、`api_bot` 子表）、`[openai_api]`（含 `api_bot`、`voice_input`、`voice_output`）、`[changelog_translate]` 整段屬於 Go，子表裡沒宣告的鍵照未知鍵保留。
- **Rust 可寫、Go 仍唯讀的段落**（編輯一律 `ErrUnportedRewrite`）：`supervisor`、`panes`、`ledger`、`share`、`preview`、`codex_history`、`agy`、`host_baseline`、`golden`（#2534 起 Go 有完整型別、預設與解析時夾值，只讀；各段一檔 `internal/config/section_<名>.go`，負整數寫進無號欄位由 `checkUnsigned` 照宣告型別擋下，未宣告的鍵（含 api_bot 的未知鍵）照 serde 列為未知、不拒檔）。鍵名大小寫照 serde 精確比對：BurntSushi 解碼前先由 `exactCase`（`section_case.go`）剔除只差大小寫的鍵（如 `[golden] TRACE`），不改到設定值並列入未知鍵、寫回時原樣保留。讀檔入口（`Load`、`OpenReader` 與熱重讀、`OpenShadowStore` 與磁碟重讀）照 Rust `parse_file_text` 呼叫 `WarnHostBaselineOnce`，同一則警告每個行程只記一次。要擁有某段，前提是 Go 型別逐欄覆蓋 Rust 欄位與預設省略規則，否則整段回到預設時會刪掉 Go 不認得的鍵。
- **新增頂層表的位置**：照 toml_edit 0.22.27，插在檔尾空行與註解（文件 trailer）之前，前面空不空行照新文字裡該表頭前的前綴（toml_edit 複製新表的 decor）（`fixture_gen` 的 `append_*` 案例）。同一次更新新增多張表時，`ownedDoc` 照 Rust `ConfigFile` 的欄位順序（server、identities、hosts、projects、build、release_triage、judge、agents、codex、claude、updates）。檔裡已有子表（例：只有 `[agents.projects]`、沒有 `[agents]`）時，新表頭插在第一個子表連同它上方的註解之前、不附加到檔尾；前面已渲染出根鍵或表才空一行。已有表（含隱含表）新增的子表插在該表子樹最後一張表之後。同一偏移上依序為前一張表的新鍵、新子表、新父表（淺的先）（`implicit_parent*`、`*subtable*` 案例）。
- **未知鍵**：由 `unknown.go` 照 `Config` 型別逐層走原始 TOML 算出（同 Rust `Keep::unknown_in`；`role_policy`／`runtime_override` 這類任意 JSON 的子樹不算未知，所以只刪其中一個鍵也寫得下去），未知鍵與未知子表（`future_key`、`[server.extra]`）原樣保留，註解保留。新文字省略整張已擁有的表（回到預設）而表裡有未知鍵時（例：只有 `[codex] STOP_HOOK = true`），保留表頭、未知鍵與註解，只刪 Go 擁有的鍵。**刻意偏離 Rust**：Rust `merge_table` 只看表名，這種表會整張刪掉（#2534 實測 `render_preserving`），Go 不跟著丟使用者的鍵。
- **寫入順序（`render`）**：① 檔案不存在 → 整份產生；② `tomltext.MergeTree`（照 toml_edit 0.22.27 的文件樹與 am-config `merge_table`／`merge_item`／`merge_array_of_tables` 移植，支援 inline 表、dotted key、BOM、撤銷取回原列；`toml_edit_fixture.json` 的 91 個 merge 案例逐位元相同），結果等於目標就採用，所以版面與 Rust `render_preserving` 一致；③ 樹狀合併的結果不等於目標（Rust 會整份重寫的情況，例如陣列表重新排序），或原檔是 CRLF（toml_edit 會把整份改成 LF）→ `tomltext.Merge` 逐段改原文；④ 兩者都不等於目標 → 整份重寫並記一次 WARN（文字同 Rust）。每一步都要重新解析後等於目標才採用，整份重寫也一樣。
- **版面與 Rust 對照**（#2473 render parity）：`TestConfigWritesLayOutTheFileLikeRust` 把 `rust_write_golden.txt` 的 1584 次寫入逐位元比對，只容許下列差異，其餘一律相同；`TestConfigWriteParityItems` 釘住真實設定形狀的幾條規則（Rust 存過的檔做不相干的修改不動版面；隱含的 `[projects.role_policy]` 補上表頭時插在第一個子表之上；既有表的新子表與新陣列列接在該表之後、`[[projects.bots]]` 之前；最後一個鍵刪掉而子表還在時保留空的表頭；省略的已擁有表裡的未知子表原地保留）。
  - Rust 每次寫出預設的 `[supervisor]`／`[panes]`，Go 未擁有這兩段，不補。
  - toml_edit 新表頭沿用該鍵第一次出現時的寫法與空白（inline 改表時寫成 `[server ]`、`[[ projects ]]`、`["projects".bots]`，陣列表清空時寫成 `projects= []`）；Go 寫標準寫法。
  - 陣列表重新排序：Rust 整份重寫，Go 搬段落、保留註解與未知鍵。
  - 省略的已擁有表（回到預設）裡有未知鍵或未知子表：Go 保留它們與表頭，Rust 整張刪掉（見上一條「未知鍵」）。
  - CRLF 檔：Go 保留 CRLF、走 ③ 逐段改，新增的行用 LF；Rust 整份改成 LF。
- **整份重寫（`render.go` 的 `fullText`）**：對齊 Rust `toml::to_string_pretty(ConfigFile)` 的段落順序、欄位順序與省略規則，註解與未知鍵會丟，與 Rust 相同。實際會走到的只有：陣列表重新排序而同組元素之間夾著別的表，以及這類「toml_edit 照舊位置輸出、順序對不上」的情況。`agents.projects` 單一字串與陣列在 Go 型別上分不出，重寫時照最後一次讀到的檔案內容決定寫法。
- **拒寫（檔案不動）**：編輯改到 Go 未擁有的段落、樹狀合併解析不了原檔、整份重寫的結果不等於目標（設定裡有 `nan`；Rust 每次寫入都會整份重寫，Go 拒絕）回 `ErrUnportedRewrite`；磁碟檔變空白、解析失敗、解析不了的 symlink、寫入前磁碟又變了，同 Rust 回錯。
- **檔案不存在**：開啟時（`OpenShadowStore`）建目錄、在 `.lock` 內再確認一次仍不存在，才以 0600 原子寫入整份預設設定，再讀回；執行中檔案被刪掉時，以記憶體裡的設定為底整份產生（同 Rust `base = None`），不退回預設值。
- **預設鍵**：缺少的已知鍵會被補上（例如 `herdr_session`）。沒有專案時根層寫 `projects = []`（同 Rust，印在第一張表與它的註解之前）；之後加專案會換成 `[[projects]]`。逐段與樹狀合併都**不補** Rust 一律會寫的 `[supervisor]`／`[panes]`（Go 未擁有）；整份產生時會寫。以 fixture `judge_change_adds_missing_server_default` 證明 Rust 的合併程式同樣會補，故 Go 一致。`ssh_port = 22`、`shared_session = false`、空 `ssh_opts`、空 `hosts`／`identities` 則省略。
- **符號連結**：寫入目標先 canonicalize（同 Rust `resolve_write_target`），讀、寫、`.lock` 都用實際路徑，連結本身保留、不換成一般檔。解析後與正式 `~/.config/agents-manager/config.toml` 同位置（含大小寫不分，為保守一律比對）即拒開（`ErrLivePath`）；比對目錄時用 `os.SameFile`。macOS 大小寫測試在 `store_darwin_test.go`，尚未在 Mac 實跑。
- **已知差異**：`identities[].host = ""` 與未寫同義（Rust 區分 `Some("")`）；`env` 空表會寫出空的 `[identities.env]` 標頭（與 Rust 相同）。`[projects.deputy]` 裡的未知鍵 Go 保留、Rust 會刪（Rust 的未知鍵路徑多一段 `?`，比對不到）。

### `config.Parse` 與 Rust `parse_config`／`parse_file_text` 對照

| 條件 | Rust | Go |
| --- | --- | --- |
| TOML 語法 | toml 0.8（TOML 1.0） | 一致：BurntSushi 另收 1.1，由 `tomltext.CheckTOML10` 拒絕 `\e`／`\x`、inline 表內換行與尾逗號、沒有秒的時間、單獨的 CR |
| 錯誤前綴 | `parse <路徑>: …` | 讀檔入口相同；直接呼叫 `Parse` 為 `parse config.toml: …`；語法與型別錯誤的內文是各自函式庫的文字 |
| 必填鍵（identities `name`／`kind`、hosts `name`／`ssh`、projects `path`／`label`、bots `name`／`kind`、deputy `bot_id`、build.remote.hosts `host`） | `` missing field `x` `` | 一致 |
| 無號欄位寫負數 | `invalid value: integer …, expected u32／u64／usize` | 一致（`checkUnsigned`，`[build]` 的 usize 欄位已納入） |
| `agents.model_mode` 不在清單（含空字串） | `unknown variant` | 一致（Go 以前把空字串當預設） |
| `[build] lease_ttl_secs` 超出 10..=86400 | 拒絕 | 一致 |
| `[build] cargo_jobs` 為 0 或大於 256 | 改用 2／256 並 WARN | 一致 |
| `[supervisor]`、`[agy]` 夾值 | 夾值並 WARN | 一致（#2534） |
| 鍵名大小寫 | 精確比對，不符即未知 | 一致（`exactCase`） |
| 未知鍵 | 每鍵一則 WARN，帶索引路徑；退役鍵不警告 | 一致，限啟動、`OpenReader` 與寫入前重讀；熱重讀不警告（Rust 同）。`config.Load`（CLI 用）不警告 |
| host_baseline 未知主機 | 每行程一次 WARN | 一致 |
| `runtime_override` 不是表（數字、字串…） | 解析收下 | Go 拒絕整份檔（更嚴） |
| 大於 2^53 的整數寫進浮點欄位 | 收下 | Go 拒絕（BurntSushi，更嚴） |
| `identities[].host = ""` | `Some("")` | 視為未寫 |

- **值的寫法**：`tomltext.Encode` 對齊 toml 0.8 `to_string_pretty`（兩個以上元素的陣列多行、四空格縮排、尾逗號；一個元素或空陣列單行；空表頭規則；區塊前空行）。
- **fixture**：`internal/tomltext/testdata/fixture_gen/` 為可重跑的 Rust 產生器（Cargo.lock 固定），產出 `toml_edit_fixture.json`，內含合併、字串、pretty、陣列表四組案例。
`supervisor.SupervisorID` 改為 `supervisorinbox.SupervisorID`。

## P3 supervisor 交辦狀態轉移（P3-3a-4，`internal/supervisor/store/transitions.go`）

| Rust（`am-supervisor/src/supervisor/store.rs`） | Go | 語意與轉譯範圍 |
|---|---|---|
| `mark_delivered` | `MarkDelivered` | 單句 UPDATE；`unknown`／`delivered` 分流，來源清單由 `assignmentstate.SourcesFor` 算出 |
| `mark_undeliverable` | `MarkUndeliverable` | `set_status_on` queued→blocked，成功才寫欄位與 inbox，同一交易 |
| `block_stale_queue_tx` | `BlockStaleQueue` | 交易內版本，delivered→blocked，不 commit |
| `settle_and_notify` | `SettleAndNotify` | 單一交易包住下一項 |
| `settle_and_notify_on` | `SettleAndNotifyOn` | 交易內版本，不 commit；`expects_review=0` 的完成改記 `assignment_noticed`／`needs_review=false` |
| `park_quota_blocked` | `ParkQuotaBlocked` | 單句 UPDATE + inbox，同交易；未移動就不通知 |
| `resume_quota_blocked` | `ResumeQuotaBlocked` | `set_status_on` quota_blocked→queued（CAS），只有真的轉移才寫欄位與通知 |
| `review` | `Review` | 先讀 `before` 再 `set_status_on`（CAS）；被別人先裁示回 `nil` |
| `review_with_followup` | `ReviewWithFollowup` | 單一交易，`expect_status` 為 CAS；續作建立、連結、稽核列同交易 |
| `FollowupIdTaken` | `FollowupIDTaken` | 具名錯誤（`errors.As`），交易回滾 |
| `Settled`、`Decided`、`FollowupSpec` | `Settled`、`Decided`、`FollowupSpec` | 欄位對應同名 |

SQL 守門：`TestTransitionSQLMatchesTheRustStoreVerbatim` 逐字比對 Rust 字面路徑；動態來源清單用 `{from}`、`{land_on}` 佔位符，佔位符本身也是 Rust 字面。

非狀態寫入（P3-3a-4 續）：`link_followup`（`LinkFollowup`）、`amend_review_evidence`（`AmendReviewEvidence`，CAS 於 `evidence IS ?`）、`hold`（`Hold`）、`defer`（`Defer`）、`extend_quota_blocked`（`ExtendQuotaBlocked`）、`settled_without_event`（`SettledWithoutEvent`）、`quota_blocked_all`（`QuotaBlockedAll`）、`reviews`（`Reviews`，欄位以 `map[string]any` 對應 Rust 的 JSON，nullable 為 `nil`）。

shortcut: `park_quota_blocked`、`resume_quota_blocked` 另有 `*On` 交易內版本供 query 層注入測試用；Go 端尚無呼叫者（shadow 模式）。

### Rust 測試對照（`store_tests/tests_crate_only.rs`、`assignment_state.rs`）

| Rust 測試 | Go 測試（`transitions_test.go` 除非註明） |
|---|---|
| `an_assignment_still_in_flight_records_its_delivery` | `TestAMarkedDeliveryMovesOnlyAnExecutingRow` |
| `a_decided_assignment_is_not_revived_by_a_late_delivery` | `TestAMarkedDeliveryMovesOnlyAnExecutingRow` |
| `unknown_delivery_is_not_folded_into_delivered` | `TestAnUnknownDeliveryIsNotFoldedIntoDelivered` |
| `a_notice_closes_itself_when_the_turn_ends` | `TestANoticeClosesItselfWhenItsTurnEnds` |
| `a_notice_that_failed_still_waits_for_agm` | `TestAFailedNoticeStillWaitsForAGM` |
| `a_task_still_waits_for_acceptance` | `TestATaskStillWaitsForAcceptance` |
| `a_finished_turn_waits_for_acceptance_instead_of_closing_itself` | `TestATaskStillWaitsForAcceptance`（同一條規則，夾具不同） |
| `a_quota_block_parks_and_then_resumes_with_a_fresh_crid` | `TestAQuotaBlockParksThenResumesAndEachNoticeLandsOnce`（fresh crid 屬 controller，未轉譯） |
| `parking_twice_does_not_wake_agm_twice` | `TestAQuotaBlockParksThenResumesAndEachNoticeLandsOnce` |
| `a_decided_assignment_gets_no_stale_quota_resume_notification` | `TestASettledRowGetsNoStaleQuotaResume` |
| `a_decided_assignment_gets_no_stale_quota_blocked_notification` | `TestADecidedAssignmentGetsNoStaleQuotaBlockedNotification`（`parity_test.go`） |
| `a_second_decision_on_a_settled_assignment_is_refused` | `TestReviewRefusesASecondDecisionOnASettledRow` |
| `a_follow_up_is_a_new_assignment_linked_to_the_old_one` | `TestAFollowupIsANewLinkedAssignmentAndKeepsTheNoticeness`、`TestLinkFollowupPointsTheOldRowAtItsContinuation` |
| `a_followup_of_a_notice_is_still_a_notice` | `TestAFollowupIsANewLinkedAssignmentAndKeepsTheNoticeness`（`expects_review` 沿用） |
| `two_concurrent_followups_on_one_parent_create_exactly_one_continuation` | `TestSixteenRacingFollowupsCreateExactlyOneContinuation`（16 goroutine） |
| `a_failed_followup_rolls_back_and_leaves_no_orphan_queued_row` | `TestAFollowupIDOwnedByAnotherRowIsRefusedAndRollsBack` |
| `settling_twice_moves_nothing_and_queues_one_event` | `TestSettlingTwiceMovesNothingAndQueuesOneEvent` |
| `a_failed_notification_rolls_the_whole_settle_back` | `TestAFailedNotificationRollsTheWholeSettleBack`（query 層包住 `CoreConn` 讓 inbox 寫入失敗，外層交易回滾） |
| `a_cancelled_assignment_is_not_resurrected_by_a_late_settle` | `TestACancelledRowIsNotResurrectedByALateSettle` |
| `a_cancelled_assignment_gets_no_stale_completion_notification` | `TestACancelledRowIsNotResurrectedByALateSettle` |
| `a_settled_assignment_with_no_event_is_found_by_the_sweep` | `TestASettledRowWithNoEventIsFoundBySweepUntilQueued` |
| `cancelling_unknown_delivery_keeps_the_evidence_that_it_may_be_running` | `TestCancellingUnknownDeliveryKeepsTheEvidenceThatItMayBeRunning` |
| `every_decision_is_recorded_with_its_actor_and_evidence` | `TestEveryDecisionIsRecordedWithItsActorAndEvidence` |
| `set_status_reports_why_a_transition_did_not_happen`（assignment_state.rs） | `assignmentstate.TestSetStatusOnReportsWhyATransitionDidNotHappen`（3a-3 已轉） |
| 併發 CAS | `TestSixteenRacingResumesMoveTheRowOnce`、`TestSixteenRacingSetStatusOnOnlyOneApplies`（16 goroutine，`-race`） |

守門類（trigger `the_guard_*`、`guards_left_by_an_older_build_*`）屬 schema，歸 P4，不轉譯。

### inbox 佇列、計數與 409 退避（P3-3a-5，`internal/supervisor/store/inbox_queue.go`）

| Rust（`store.rs`） | Go | 語意 |
|---|---|---|
| `defer_conflict` | `DeferConflict` | 只動 `queued`；加 `busy_rounds`、不加 `attempts`，`conflict_since` 只在第一次寫 |
| `open_assignment_count`、`awaiting_review_count`、`open_inbox_count`、`pending_count` | 同名 | `pending_count`＝未結交辦數＋未處理 inbox 數，兩句各自讀，同 Rust |
| `mark_delivered_inbox`（Rust 僅測試用）、`defer_notify` | `MarkDeliveredInbox`、`DeferNotify` | 同一交易逐筆 UPDATE |
| `give_up_inbox_and_notify` | `GiveUpInboxAndNotify`／`GiveUpInboxAndNotifyOn` | `delivered→gave_up` 與 `inbox_gave_up` 事件同交易；失敗一律回 `false` |
| `pending_inbox`、`delivered_inbox`、`due_inbox`（Rust 僅測試用） | 同名，回 `[]InboxRow` | |
| `exhausted_inbox`、`EXHAUSTED_SCAN_LIMIT`、`Exhausted` | `ExhaustedInbox`、`ExhaustedScanLimit`、`Exhausted` | 歸屬用 `ownerExpr`（＝`roles::OWNER`），樣本上限 20、總數另算 |
| `responder_undelivered` | `ResponderUndelivered` | |
| `delivery_critical_anywhere` | `DeliveryCriticalAnywhere` | 沿用 `deliveryCriticalAnywhereSQL` |

SQL 守門：`TestTheInboxQueueSQLMatchesTheRustSourceVerbatim`。

| Rust 測試（`store_tests/tests_crate_only.rs`） | Go 測試（`inbox_queue_test.go`） |
|---|---|
| `pending_counts_open_work_as_well_as_unhandled_news` | `TestPendingCountsOpenWorkAsWellAsUnhandledNews`（另斷言 `AwaitingReviewCount`） |
| `notifications_are_retried_a_bounded_number_of_times_and_never_dropped` | `TestNotificationsAreRetriedABoundedNumberOfTimesAndNeverDropped` |
| `a_patrol_claimed_event_that_routes_to_the_responder_is_the_patrols_when_it_runs_out_of_retries` | `TestAPatrolClaimedEventThatRoutesToTheResponderIsThePatrolsWhenItRunsOutOfRetries` |
| `the_exhausted_probe_samples_a_bounded_batch_but_counts_them_all` | `TestTheExhaustedProbeSamplesABoundedBatchButCountsThemAll` |
| （controller 測試間接覆蓋 `defer_conflict`、`give_up_inbox_and_notify`） | `TestDeferConflictCountsBusyRoundsAndKeepsTheFirstConflictTime`、`TestGiveUpMovesOnlyADeliveredEventAndNotifiesInTheSameTransaction`、`TestDeliveryCriticalAnywhereIsFalseOnAQuietStore` |

### 列表讀取、事件清理與收尾（P3-3a-6，`internal/supervisor/store/reads.go`）

| Rust（`store.rs`） | Go | 語意 |
|---|---|---|
| `inbox` | `store.Inbox` | 最新在前，帶 limit（`supapi.Reads.Inbox` 的實作來源） |
| `open_inbox`、`ack_inbox`（Rust 僅測試用） | `store.OpenInbox`、`store.AckInbox` | 未 ack 的最舊在前；ack 不分角色（角色版是 `AckRole`） |
| `prune_handled_events`、`PRUNE_HANDLED_AFTER_SECS`、`PRUNABLE_KINDS` | `store.PruneHandledEvents`、`PruneHandledAfterSecs`、`PrunableKinds` | 只刪 handled 且超過 60 天的流水帳三類；`ops_alert:daemon:host_baseline:*` 例外保留 |
| `approvals`、`approval_by_request` | `store.Approvals`、`store.ApprovalByRequest` | |
| `approval_decisions`、`approval_decisions_for` | `store.ApprovalDecisions`、`store.ApprovalDecisionsFor` | 回 `map[approval_id][]map[string]any`，每筆加 `at`；非 JSON 或無 `approval_id` 的列略過 |
| `leases` | `store.Leases` | 依 resource 排序 |
| `incidents` | `health.Incidents` | 與 `OpenIncident`／`ResolveIncident` 同套件 |
| `decision_status` | `store.DecisionStatus` | 原本的私有函式改匯出 |

已在他處的：`clear_restart_holds`（`lease.go`，P3-3d）、`defer_conflict`（P3-3a-5）、`block_stale_queue_tx`（`BlockStaleQueue`）、`delivery_critical_*_sql`（`query.go` 私有）、`assignments_idle_since`／`assignments_undelivered_since`（`health/probes.go`，只取探針欄位）、`create_approval_*` 各變體（`CreateApproval` 以 `ApprovalRequest` 欄位與 `notify` 參數涵蓋）、`resolve_incident_notifying`／`open_incident_notifying`（`health/incident_db.go`）。未移植：`migrate`（P4 schema 接手單）；Rust 僅測試用的 `insert_assignment`、`decide_approval` 以 `InsertAssignmentLinked`、`DecideApprovalFrom` 代替。

SQL 守門：`TestTheReadSQLMatchesTheRustSourceVerbatim`（含兩個常數）、health 的 `sqlIncidents`。`store_tests` 全部 75 條的對照見 `reports/go-p3-3a-test-mapping.tsv`：67 條已轉、1 條部分（fresh crid 屬 controller）、7 條屬 P4 schema。


## P3 OpenAI Responses API 編解碼、價表與 provider（P3-4c，`internal/apibot/openai`）

本單只有元件與可注入 HTTP port，**沒有接任何路由、帳本或 runtime**。直接沿用 `internal/apibot/core` 共用型別（`Message`、`Response`、`ToolCall`、`ToolResult`、`StopKind`、`StopReason`、`TurnOutput`、`State`、`Codec`、`SessionOptions`、`Transport`、`StreamProgress`、`PushTail`、`APIError`、`ErrorCode`）與 `ports.APIHTTPPort`／`portstest.FakeAPIHTTP`，並在 `core` 補齊共用的 `State.ProviderID`、`Provider`（`core/provider.go`）與 `QuoteError`／`QuotedRequest`／`ReservationQuote`／`UsageQuote`／`QuoteProvider`（`core/quote.go`）；`openai` 套件無中立型別副本。

| Rust 來源（`daemon/src/api_bot/openai/`） | Go | 語意與對照 |
|---|---|---|
| `sse.rs`（`SseParser`、`SseEvent`、`SseError`、`MAX_EVENT_BYTES`／`MAX_LINE_BYTES`） | `sse.go`（`SseParser`、`SseEvent`、`SseError`、`MaxEventBytes`／`MaxLineBytes`） | `\n`／`\r\n`／`\r` 行尾、多行 `data:`、`:` 註解、8 MiB 上限、UTF-8 驗證，任意切塊結果一致；`SseEvent` 的 `String`／`GoString`／`LogValue` 只印事件型別與資料長度 |
| `pricing.rs`（`PriceTable`、`Usage`、`UsageError`、`cost_microusd`、`quote_upper_bound*`、`input_token_bound`、`settle`） | `pricing.go`（`PriceTable`、`Usage`、`UsageError`、`CostMicrousd`、`QuoteUpperBound*`、`InputTokenBound`、`Settle`） | `math/big.Int` 無溢位整數有理數結算與進位，3 份日期價表與 `daemon/src/api_bot/openai/fixtures/*.json` 逐項比對（`scripts/ci-rules.tsv` 已加 `go`） |
| `codec.rs`（`Request`、`ReplayItem`、`InputItem`、`ResponseAssembler`、`ModelOutput`、`Outcome`、`Update`、`ErrorClass`、`ClassifyError`、`ClassifyHTTP`） | `codec.go`（同名型別與函式） | JSON 編解碼一律走 `internal/serdejson`（鍵序與 Rust `BTreeMap` 一致）；`ReplayItem`／`InputItem`／`Request`／`ToolCall`／`Update`／`ModelOutput`／`Outcome` 的 `String`／`GoString`／`LogValue` 只印型別／長度並遮蔽 `encrypted_content` 與使用者原文；`ResponseAssembler` 嚴格交叉核對串流與 `response.completed` |
| `provider.rs`（`OpenAiCodec`、`OpenAiRequest`、`OpenAiQuote`、`OpenAiProvider`、`ScrubError`） | `provider.go`＋`apibot/core`＋`ports.APIHTTPPort` | 實作 `core.Codec` 與 `core.Provider`，報價實作 `core.QuoteProvider`，錯誤走 `*core.APIError`，串流進度走 `core.StreamProgress`＋`core.PushTail`；HTTP 經 `ports.APIHTTPPort`（共用 `core.NewLiveHTTP` 以 `*http.Transport` 單次 `RoundTrip` 拒追隨 redirect，測試注入 `portstest.FakeAPIHTTP`）；計時走 `ports.Clock`（`nil` 預設 `core.NewLiveClock`）；錯誤遮蔽經 `ScrubError`＋`judge.Mask` 之後才寫 `slog.Warn`；endpoint 一律只收官方 HTTPS 443 |
| `am_config::openai_api_efforts_for_model` | `config.OpenAIAPIEffortsForModel`（`internal/config/openai.go`） | 直接複用 `config.EffortsForKind(kinds.OpenAIAPI)`／`EffortsForKind(kinds.ClaudeAPI)` 依模型傳回允許之 effort 清單 |

- 防洩漏（第二審退回修正）：
  - 上游 HTTP 錯誤的 `slog.Warn`（`openai api http error response`）在 `Send` 內 `ScrubError` 之後才記，且只帶 status、kind／request-id 的遮罩值；`sendInner` 不再記 log。
  - 所有會帶內容或憑證的型別，`String`／`GoString`／`LogValue` 只印長度、型別標籤或遮罩值。`core.SafeLabel` 只放行 `[a-z0-9._-]`、長度 ≤ 64 的識別字（模型名、事件名、角色），其餘印 `<len=N>`；`core.EndpointOrigin` 只印 scheme 與 host，不印 query 與使用者資訊。
  - `slog` 的 JSON handler 對沒有 `LogValue` 的結構會反射所有欄位（含金鑰），因此 `Transport`、`State`、`Message`、`Response`、`Payload`、`Pending`、`APIError`、`ToolSpec`、`IncompleteReason`、`ErrorClass` 都實作 `LogValue`。
  - 已知差異：`SafeLabel` 允許 `-`（模型名需要），理論上一段小寫且含 `-` 的金鑰若被當成模型名仍會印出；金鑰不會流到這些欄位（錯誤路徑先 `ScrubError`），這個前提由 `TestHTTPErrorEchoingKeyInCodeAndRequestIDNeverLeaksIntoLogOrError` 守住。
  - 測試：`openai/leak_test.go`（含 `TestOpenAITypesNeverLeakUserTextOrSecretsInFmtOrJSONLogs`、`TestHTTPErrorMessageEchoingThePromptNeverReachesLogs`）與 `core/redact_test.go`；移除對應守門（Warn 前移、`ToolCall.Name` 改回原文、`Transport.LogValue` 拿掉）即紅。
  - 反射守門（`internal/apibot/redactguard`）：`core` 與 `openai` 各有 `redaction_guard_test.go`，以 `go/parser` 讀本套件原始碼列出所有匯出型別，未登錄者直接失敗；登錄的型別以哨兵字串填滿所有字串欄位（值與指標各一份），檢查 `%v`、`%+v`、`%#v`、`%s`、slog JSON、slog Text 六種輸出皆不得含哨兵。
  - 錯誤字串（`Error()`）同樣受守門：識別字段走 `SafeLabel`，自由文字只印長度。`APIError` 的 `Error()` 改為值接收者，`CodecError`、`UsageError`、`ProviderInitError`、`OpenAiRequest` 的 `String`／`LogValue` 皆為值接收者，以值傳入也不會印出內容。
  - 豁免（`Exempt`，只放確定無內容的型別）：`JoinOutcome`、`ReceiptError`、`ReceiptState`、`Saved`、`Disposition` 是封閉的程式常數字串枚舉，外部輸入不會建構它們；容器（`Payload`、`Stored`）印這些值時仍走 `SafeLabel`。
  - 移除驗證：拿掉 `OpenAiRequest` 的值接收者、`ToolCall.String`、`ResponseAssembler.String` 各自即紅；新增未登錄的匯出型別即紅。
- 黃金對照：`godaemon/internal/apibot/openai/testdata/responses_sse_golden.json` 由 Rust `sse.rs`／`pricing.rs`／`codec.rs` 原碼產出，`TestRustGoldenParityRequestsAndArbitraryChunking` 驗證請求 wire 位元組、微美元報價與 4 條 SSE 串流在固定切塊、64 組 LCG 隨機切塊與 `\r\n`／`\r` 行尾下皆與 Rust 逐項一致。
- 測試對照見 `reports/go-p3-2457-test-mapping.tsv`：轉譯 `tests.rs`（35）、`leak_tests.rs`（3）、`progress_tests.rs`（1）、`provider_tests.rs`（15＋1 改以 `-race` 驗完整回合），另附 Go 黃金對照與假 `APIHTTPPort` 串流取消測試。
- 未移植（延後）：`cap.rs`（`reserve_scoped`，待 `db` 帳本單）、`key_tests.rs`（`key_file::key_status`、`ConfigKeySource`、`OpenAiConfigKeySource`，待 runtime／key 檔單）、`provider_tests.rs` 中依賴 `anthropic::AnthropicProvider` 與 `pricing::DirectGlobal` 之跨 provider 反向斷言。
- 接線約束：移植 runtime `turn_outcome` 時，使用者看到的失敗原因必須從 `APIError` 的 `Kind`／`Message`／`RequestID`（已 scrub）組出（對齊 Rust `format_http_failure_reason`、`format_stream_abort_reason`，含 `api_invalid_response:{d}`），不可呼叫 `err.Error()`——它只印長度，對應 Rust 的 `Debug`，僅供 log。
## P3 地基（P3-0p）：可寫開檔、每次呼叫預算、本機 bwrap 執行

| 項目 | Go | 對照 Rust | 備註 |
|---|---|---|---|
| 每次呼叫的逾時預算 | `ports.WithExecBudget`／`ports.ExecBudget`，由 `hostexec.run` 讀取 | `bash.rs` 的 `timeout`、`remote.rs` 的 `ssh_exec_*_timeout` | 以 context 傳遞，不改 `HostExecPort` 介面；沒設時仍用 Port 的 `DefaultTimeout`，已設的 ctx 截止時間仍取較早者 |
| 可寫的受限開檔（editor 目標） | `fsbound.OpenEditTarget`（`EditRead`／`EditWrite`／`EditCreate`） | `editor.rs::Editor::open` | 每一層 `O_NOFOLLOW`；建立用 `O_CREAT｜O_EXCL` 權限 0600；寫入要求單一連結一般檔；讀取允許目錄與單連結以外的一般檔（與 Rust 同）；超過上限拒絕；錯誤分成 `ErrEditUnresolved`（ENOENT，對應 Rust 的 canonicalize 失敗）與 `ErrEditRefused`（openat 失敗）；根目錄讀取用 `openat(".")` 另開描述，不與 root 共用讀取位置；所有 fd 以 `O_CLOEXEC`／`F_DUPFD_CLOEXEC` 取得；寫回用 `ReplaceContent`（`WriteAt(0)`＋`Truncate(len)`＋`Sync`，對齊 `editor.rs` 的 `set_len`），新內容較短時不留舊尾端 |
| 本機 bwrap 執行 | `ports.SandboxExecPort.ExecSandboxed`，`hostexec` 的 `sandbox_linux.go` | `bash.rs::execute`／`supervise`（Linux） | workspace fd 經 `ExtraFiles` 成為子行程 fd 3，`--bind-fd 3 /workspace`；內層腳本檢查 `dev:ino` 與開啟時相同，否則 exit 125；子行程環境只有 `PATH`、`LANG`；啟動前以 `close_range(3, ∞, CLOEXEC)` 讓父行程其餘 fd 不被繼承；`SandboxSpec.Validate` 對齊 Rust `Limits::validate`（逾時 0 < t ≤ 300 s、輸出 1 B–1 MiB，否則 `invalid command limits`）；輸出上限 stdout／stderr 各半，超過即殺整個行程群組並回 `command output limit exceeded`（PortFailed）；逾時回 `command timed out`、取消回 `cancelled`（PortUnavailable，原因保留於 `Unwrap`）；逾時與取消殺整群組 |

已知差異：
- 非 Linux 的 `ExecSandboxed` 一律回 `bash isolation unsupported on this platform`；非 unix 的 `OpenEditTarget` 一律回 `ErrEditUnsupported`（Rust 端的 Windows editor 另有實作，Go 目前只提供 stub）。
- 錯誤字串 Go 端多半與 Rust 相同，但 Go 另有 `PortErrorKind` 分類（Rust 只回字串）；呼叫端以 kind 或 `errors.Is` 判斷，不比對字串。
- 逾時下限：Rust `Limits::validate` 只拒絕 0（允許亞秒），Go 同樣只拒絕 `≤ 0`；4d 的 `tools.Limits` 也只拒絕 0，兩者一致。
- Go 的 sandbox 測試需要 `/usr/bin/bwrap` 能跑；不能跑時該測試 `Skip`，不視為通過。
- `ExecSandboxed` 目前沒接進 `ports.RuntimeSet`；`portstest.FakeSandboxExecPort` 提供 Replay 假實作，正式接線由 4d 決定。


## P3 API bot 遠端工具（P3-4d 第一段，`internal/apibot/tools`）

對照 Rust `daemon/src/api_bot/tools/remote.rs`（遠端主機專案的 `bash` 與 `str_replace_based_edit_tool`）。執行一律走 `ports.HostExecPort.Exec`（本機／SSH 由 `hostexec` 正式實作），SSH 引號用 `hosts.SHQuote`，`PATH` 前綴用 `hosts.RemotePathPrefix`（同 Rust `ssh_exec_path_timeout`）。`bash` 先過 `killguard.CheckCommand`，指令超過 64 KiB 拒絕。

| Rust 來源 | Go | 備註 |
|---|---|---|
| `remote.rs::RemoteTools::{new,execute,bash,read,write,editor}` | `Remote`（`NewRemote`、`Execute`） | 連線狀態由組裝端以 `Connected` 注入；錯誤字串逐字對齊 Rust（模型會看到） |
| `remote.rs::{normalize_root,resolve_path,shell_path,join_root,components}` | `path.go` | 純字串檢查，`..` 一律拒絕，`/workspace` 別名，`~` 只展開開頭 |
| `remote.rs::{bash_script,parse_bash_reply}` | `script.go` | marker 隨機產生（16 bytes）；輸出截斷在 UTF-8 字元邊界 |
| `remote.rs::{read_script,parse_read_reply,create_script,replace_script,parse_write_reply}` | `script.go` | 腳本位元組與 Rust 相同；`AM_BINARY`、`AM_BIG`、非 UTF-8 拒絕 |
| `remote.rs::{render_dir,render_view,apply_str_replace,apply_insert}` | `text.go` | view 格式 `行號\t內容`，與本機 editor 相同 |
| `bash.rs::Limits` | `tools.go::Limits` | timeout 大於 0 到 300 s、輸出 1 B–1 MiB，否則 `invalid command limits` |
| `str_replace_based_edit_tool` 的 `input` 解析 | `jsonInt`／`jsonUint` | `json.Number`（`UseNumber()` 解碼）與 `float64` 都接受；`json.Number` 的 `2.0`、`1e2` 視為非整數（同 Rust `as_u64`／`as_i64`），`float64` 只接受整數值且不超過 2^53（解碼後已分不出 `2.0` 與 `2`） |

已知差異（皆為 Go 較嚴或同等，不改變放行範圍）：
- 逾時：Rust 的 ssh 內層逾時是 `limits.timeout + 5s`、外層 `limits.timeout`。Go 的 `bash` 外層仍是 `limits.timeout`（tool 的 context），`read`／`write`／`bash` 的內層預算以 `ports.WithExecBudget` 傳入 `limits.timeout + 5s`，`hostexec.Port` 不再受 `DefaultTimeout`（預設 30 s）截短。
- 非零 exit：ssh 執行結果 exit 非 0（不論是否為 shell 腳本的 marker 回報）一律回錯 `ssh <host> failed (exit N): <stderr>`，同 Rust `ssh_exec_timeout` 的 `bail!`；錯誤字串格式近似，不逐字（Rust 的 exit status 顯示為 `exit status: N`）。
- 測試以本機 `/bin/sh` 與 `/bin/bash` 驗 shell 語意，檔案為 `//go:build unix`；正式程式碼本身不含平台限制。

接線：組裝 `Remote` 的一端（`NewRemote` 的呼叫者）以 `UseNumber()` 或一般 `json.Unmarshal` 解碼工具 input 都可以；`insert_line` 兩種數字型別都接受。與 Rust 的差異：接線端若用一般解碼，`insert_line: 2.0` 會被當成 `2` 接受，Rust 則拒絕。`Call`、`Remote`、`RemoteConfig` 的 `String`／`GoString`／`LogValue` 不印 input 內容（`Call` 只印工具名與 input 鍵數），由 `redactguard` 守門。
未移植（停下回報，屬下一段）：
- `bash.rs` 與 `editor.rs` 的本機工具（`LocalTools`）組裝：底層能力已由 P3-0p 提供（`ports.SandboxExecPort.ExecSandboxed` 為 bwrap 沙箱、`fsbound.OpenEditTarget` 為可寫開檔）；`LocalTools` 本身與 `set_len` 等編輯路徑留下一段。兩者缺一就不能 fail-open，`LocalTools` 組裝前不得接線。
- `daemon/src/api_bot/tests.rs` 中 `LocalTools` 的三個 `macos_local_*` 測試隨 `LocalTools` 一併轉譯。
- **5a 已知差異**（P3-5a 段五，#2473）：
  - inline 寫法的 `hosts = [...]` 陣列改寫成 `[[hosts]]` 時，元素內未知鍵會丟失（Rust 同）。
  - inline 的 identity `env` 改由樹狀合併就地改寫（同 Rust）。
  - 缺 `herdr_session` 且沒有 `[server]` 的 hosts 檔可以編輯，`[server]` 由合併補上。
  - CRLF 檔的新增行一律用 LF。
  - `sameLocation` 大小寫比對用 `strings.EqualFold`，偏保守（可能把僅大小寫不同的路徑視為同一個而拒開）。

### 回滾與投影：Rust 測試對照（P3-5a 段六，#2473）

- **undo**（`internal/config/undo.go`）：移植 `crates/am-config/src/config_undo.rs` 的通用 TOML 樹回滾，對象為 `projects`、`projects[N].bots`、`hosts`、`identities`、`build.remote.hosts`；依列鍵（id／name／host＋path／host＋user）對齊，衝突報錯指出列或欄位。
- **重複唯一鍵檢查**：Rust 在型別化 `ConfigFile` 上做；Go 的 `Config` 尚未擁有 `projects`／`bots`，改在通用樹上做。`projects` 列缺 `host` 時視為 `local`（Rust 欄位有預設，此處為推定，待 Go 擁有 projects 時對齊）。
- **投影路徑**（`projection.go`）：`ProjectedPath` 對齊 `am-config` 的 `projected_path`：本機取真實路徑、解不開照原文，遠端照原文。

| Rust 測試／函式 | Go 測試 | 狀態 |
|---|---|---|
| `config_undo::restores_added_deleted_and_modified_rows_by_key` | `TestUndoRestoresAddedDeletedAndModifiedRowsByKey` | 已移植 |
| `config_undo::conflicts_with_overlapping_changes_name_the_affected_row_or_field` | `TestUndoConflictsNameTheAffectedRowOrField` | 已移植 |
| `config_undo::restoring_a_deleted_bot_conflicts_when_its_name_has_been_reused` | `TestUndoRestoringDeletedBotConflictsWhenItsNameWasReused` | 已移植 |
| `config_undo::a_rollback_never_creates_a_duplicate_unique_key` | `TestRollbackNeverCreatesADuplicateUniqueKey` | 部分：只比對純函式的錯誤。磁碟回滾已由段八的 `Store.Undo` 提供（寫檔前先跑 `undoEnsureNoNewDuplicates`，拒絕時不寫檔）；Rust 版「檔案維持現狀」的整段斷言要撤銷 `projects`，Go 要到 projects 可寫（#2510 段一）才能照搬 |
| `config_undo::a_rollback_still_runs_when_no_new_duplicate_appears` | `TestRollbackStillRunsWhenNoNewDuplicateAppears` | 已移植（通用樹版） |
| `config_undo::undo_on_disk`（`ConfigStore::undo_at`） | `TestUndoRestoresTheFileByteIdentical`、`TestUndoKeepsAConcurrentEditToAnotherOwnedKey`、`TestUndoRefusesWhenTheSameFieldWasEditedConcurrently`、`TestChangeReportsBaseAndWrittenText` | 已移植（`Store.Change`／`Store.Undo`，見下方段八）；檔案原本不存在時開 store 就先寫出預設 config，首次寫入的撤銷不可達 |
| `am-config::projected_path` | `TestProjectedPathCanonicalizesOnlyLocalExistingPaths` | 已移植（本機 symlink、缺檔回原文、遠端原文） |
| `ConfigChangeHooks::validate_projection`（daemon `projection::app_ports_p2`） | `TestValidateProjectionBlocksTheWrite`、`TestTheStoreCallsTheInjectedHooksInOrder` | 已移植：`configcheck.Hooks.ValidateProjection`＝`configcheck.Validate`（見下方段九） |
| `app_ports_p2::the_store_calls_the_injected_hooks_in_order_and_a_refusing_hook_blocks_the_write` | `TestTheStoreCallsTheInjectedHooksInOrder`、`TestValidateProjectionBlocksTheWrite` | 已移植 |
| `ConfigStore::update_guarded_at` 的 `guard` | `TestAGuardRunsAfterValidationAndBlocksTheWrite` | 已移植（`Store.ChangeGuarded`） |
| `projection::hand_edited_hosts_are_validated_like_the_api_validates_them` | `configcheck.TestHandEditedHostsAreValidatedLikeTheAPIValidatesThem` | 已移植 |
| `projection::duplicate_ids_and_names_are_refused_before_they_merge_into_one_row` | `configcheck.TestDuplicateIDsAndNamesAreRefusedBeforeTheyMergeIntoOneRow` | 已移植 |
| `projection::rejects_invalid_project_and_bot_ids` | `configcheck.TestRejectsInvalidProjectAndBotIDs` | 已移植（只驗純函式；Rust 版經 `project_config` 與 DB） |
| `projection::projection_rejects_reserved_env_and_nul_args_from_hand_edited_config` | `configcheck.TestProjectionRejectsReservedEnvAndNULArgsFromHandEditedConfig` | 已移植 |
| `app_ports_p2::a_zero_ssh_port_is_refused_before_it_can_be_written` | `configcheck.TestAZeroSSHPortIsRefusedBeforeItCanBeWritten`、`TestHandEditedFileKeepsExplicitBlankSessionAndZeroPort` | 已移植 |
| `projection::an_identity_name_is_resolved_on_the_bots_own_host` | `configcheck.TestAnIdentityNameIsResolvedOnTheBotsOwnHost` | 已移植（只驗純函式） |
| `projection::a_host_named_local_refuses_to_project_instead_of_hijacking_the_local_host`、`a_hand_edited_option_looking_ssh_target_refuses_to_project` | `configcheck.TestAHandEditedInvalidHostRefusesEveryWriteAndLeavesTheFile` | 部分：驗證層與「檔案不動」已移植；開機投影（`project_config_at_startup`）歸投影接線單 |
| `ConfigChangeHooks::audit_*`（daemon `config_audit`） | `TestHooksAuditExternalChangeAndWrite`、`configcheck.TestExternalRewritesAndOwnWritesAreBothLogged` | 已移植：`configcheck.Hooks.AuditExternalChange`／`AuditWrite`（見下方段十）；`AuditReloadUnchanged` 未移植（Go 不追蹤 mtime） |
| `config_audit::diff_names_removed_and_added_bots_by_id` | `configcheck.TestDiffNamesRemovedAndAddedBotsByID` | 已移植（另補沒有 id 的列 `?name`／`?path`） |
| `config_audit::a_self_reported_caller_never_fills_the_verified_bot_slot` | `configcheck.TestASelfReportedCallerNeverFillsTheVerifiedBotSlot` | 已移植 |
| `config_audit::a_request_without_the_headers_records_dashes` | `configcheck.TestARequestWithoutTheHeadersRecordsDashes` | 已移植（另補非可見 ASCII 標頭記 `-`、160 字截斷） |
| `config_audit::http_caller_is_dash_outside_a_request_and_the_request_inside_one` | `configcheck.TestHTTPCallerIsDashOutsideARequestAndTheRequestInsideOne` | 已移植（task_local 改為 ctx 值） |
| `config_audit::a_callsite_first_hit_on_another_thread_while_capturing_still_reaches_the_capture` | — | 不移植：tracing-core callsite 快取的測試輔助缺陷，slog 沒有對應機制 |
| `projection::external_rewrites_and_own_writes_are_both_logged` | `configcheck.TestExternalRewritesAndOwnWritesAreBothLogged` | 已移植（改 Go 擁有的 `server.herdr_session` 觸發寫入；Rust 版改 `projects[0].label`，Go 不擁有 projects；不斷言呼叫位置） |
| `am-config::model_mode_defaults_and_persists` | `TestModelModeDefaultsAndPersists` | 已移植（P3-5a 段十一，`[agents]` 改為 Go 擁有） |
| `am-config::updates_section_round_trips_and_refreshes_hot` | `TestUpdatesSectionRoundTripsAndRemovedWhenEmpty` | 已移植寫入半（熱重讀半由 `reader_test.go` 涵蓋）；另斷言 `auto` 清空時整段拿掉 |
| `am-config::a_section_reset_to_its_default_is_removed_not_kept_as_an_unknown_key` | `TestASectionResetToItsDefaultIsRemovedNotKeptAsAnUnknownKey` | 已移植（`[codex]`；另補 `[claude]` 非預設寫回） |
| （`[judge]`、`[release_triage]` 擁有） | `TestJudgeEditFillsEveryFieldLikeRustAndResetRemovesIt`、`TestReleaseTriageKeepsGhBinAndProjectIDs` | Go 守門：補齊預設欄位、回預設整段移除、陣列改寫照 Rust `same_value` |
| `am-config::codex_instant_interrupt_is_off_unless_the_config_turns_it_on`、`codex_stop_hook_is_off_unless_explicitly_enabled` | 讀取：`reader_test.go`；寫入：`TestDefaultCodexAndClaudeSectionsAreNotWrittenAndRoundTrip` | 已移植（預設不寫出 `[codex]`，開關打開寫出、重讀相等，關回預設整段拿掉） |
| `am-config::an_empty_config_does_not_write_the_default_claude_section` | `TestDefaultCodexAndClaudeSectionsAreNotWrittenAndRoundTrip` | 已移植（寫入路徑：預設不寫出 `[claude]`，`exclude_dynamic_system_prompt = false` 才寫） |
| （空陣列＝預設，Rust `Vec::is_empty`／`PartialEq`） | `TestAHandWrittenEmptyArrayIsTheDefaultAndDoesNotBlockWrites`、`TestRemovingTheLastEntryToAnEmptySliceWrites`、`TestAnEmptySliceEditIsANoOp`、`TestUndoOfRemovingTheLastEntryRestoresItNextToALaterEdit`、`TestAnEmptyMapInAnUnownedSectionDoesNotCountAsAnEdit`、`TestEqualSeesEveryConfigField` | Go 守門：`config.Equal` 比較時把具型別欄位的空 slice／map 視同 nil（`equal.go`），用在預設判斷、寫回比對、無變更判斷與撤銷的樹；手寫 `= []` 不再擋住任何寫入，該段照 Rust 拿掉；移到空之後撤銷會還原 |
| （`role_policy`／`runtime_override` 是 JSON 值，Rust `serde_json::Value` 逐值比較） | `TestEmptyValuesInsideJSONShapedFieldsAreDataNotDefaults`、`TestUndoKeepsEmptyValuesInsideJSONShapedFields` | Go 守門：`any` 值裡的空陣列是資料，`config.Equal` 與撤銷的樹不正規化，不相干的寫入與撤銷都原樣保留 |
| （5k `PUT /api/settings/time-zone`、`auto-update` 經 `Store.Update`） | `TestTimeZoneWriteKeepsCommentsUnknownKeysAndAgentProjects`、`TestTimeZoneOnAFileWithoutAgentsAppendsTheSection`、`TestFleetOperatorsAndAgentsResetRemoveTheTable`、`TestAgentProjectsAreOwnedAndKeepTheirShape`、`TestAgentsHeaderGoesAboveAnExistingAgentsProjectsTable`、`TestOwnedSectionWriteIsAuditedAndUndoable`、`TestUndoOfTimeZoneKeepsAConcurrentAutoUpdateEdit` | Go 守門：註解／未知鍵／`[agents.projects]` 保留、整段回預設移除、`agents.projects` 擁有（One 字串、Many 陣列照原型別）、稽核與撤銷 |
- **接線約束**：寫檔前必須先以（合併後的樹、`latest`、`before`）呼叫 `undoEnsureNoNewDuplicates`，順序對齊 Rust `ensure_no_new_duplicates`；先寫檔再檢查會留下已造成重複的設定。
- **路徑展開**：`ProjectedPath` 只展開 `~`、`~/`（同 Rust `canonical_path`）；`$HOME/…`、`${HOME}/…` 原樣送去 canonicalize，解不開就回原字串。

## P3 API bot 單回合執行器（P3-4e，`internal/apibot/runner`，#2478）

Rust `api_bot` 的 `runner`、`adapter`、`completion`、`sweeper` 移植。Rust 測試對照見 `reports/go-p3-4e-test-mapping.tsv`。

| Rust | Go |
|---|---|
| `runner.rs` `run`／`run_with_wrap_up`／`checkpoint` | `run.go` `Run`／`RunWithWrapUp`（`Model`、`Tools`、`Journal` 窄介面） |
| `adapter.rs` `ApiBotAdapter` | `adapter.go`（`New`、`Rebind`、`Complete`、`Execute`）與 `journal.go`（`Save`、`reserve`、`settle`） |
| `completion.rs` | `completion.go`（`ConsumeReceipt`、`StoreDurableAfterJoin`、`ProbeAfterJoin`、各種通知） |
| `sweeper.rs` | `sweeper.go`（`Sweeper.SweepOnce`／`Loop`／`DetectStuck`） |
| `State` 序列化 | `state.go`（`EncodeState`／`DecodeState`／`CloneState`） |

### 行為要點
- cursor 鎖永不跨網路 I/O；每次 attempt 一次性 permit；`Complete` 取得 permit 的只有一個並行呼叫（`-race` 測試）。
- 新 session 的 checkpoint 帶 `v:2` 與 provider 標籤；舊的無標籤 checkpoint 視為 anthropic 並以無標籤存回；別家或未知標籤在任何 durable 變更之前拒絕。
- `Rebind` 凍結原 system；續接前先確認 provider 一致，失敗不改 owner。
- 取消後的 DB 寫入一律用 `context.WithoutCancel`；回滾用的 state 快照是深拷貝。
- `runtime_outcome` 的使用者原因只從 `*core.APIError` 已 scrub 的欄位組出（4c 接線約束），`JournalFailure.Reason()` 把 `db_write_failed` 對應成 `journal`。
- 新匯出且帶內容的型別（`Halt`、`RunError`、`SaveDiag`、`StuckInfo`、`StuckBotEntry`）都有遮蔽的 `String`／`GoString`／`LogValue`，並登錄在 `redaction_guard_test.go`。

### 已知差異與捷徑
- shortcut：`CoreStore.Write` 看不到 rollback 失敗；commit 失敗一律回 `ErrAmbiguous`。
- `SaveDiag` 不帶 sqlite 錯誤碼；sweeper 在 commit 後才移除 cursor。
- `DecodeState` 與 serde 一致，容忍未知欄位。
- 接線約束：registry stop race、turn deadline、stuck_turns reconcile 屬 4a2／4f，由 runtime 實作 `Events`、`SweeperEnv` 與 `KeySource`。
## P3 主機連線（P3-5b 第一、二段，`internal/hosts`、`internal/hosts/mgr`）

- `hosts.SSHArgs`：每條 ssh 共用的參數（BatchMode、ServerAlive、`-p`、使用者的 `ssh_opts`、ConnectTimeout 放在後面讓使用者的值蓋得過）；`hostexec` 的遠端指令改用它，不各自寫。
- `hosts.RemoteSessionScript`：遠端 herdr session 啟動腳本，與 `hosts.rs` 的 `remote_session_script` 位元組一致（測試直接讀 Rust 原始碼比對）；`ParseRemoteSession` 解析 `AM_*` 輸出。
- 控制目錄 `hosts.ShortDir`（`/tmp/agents-manager-<uid>[-slug]`）與 `EnsurePrivateDir`（自己的 0700 真目錄，拒絕符號連結與他人權限）；非 unix 為 fail-closed 的 stub，ssh master 在該平台不可用。
- `hosts/mgr.Manager`：權威交給 `hostauth`（世代、fence、Apply／Remove／Reconnect），這裡只管連線生命週期：每台一個 supervisor（退避 1s→30s）、`ssh -N -M` master（ExitOnForwardFailure、StreamLocalBindUnlink、`-L` 轉發到 `ShortDir/<name>.sock`）、herdr 經 relay 的 ping、斷線偵測（master 結束或 ping 失敗）。
- 換設定、移除、重連一律先在 `hostauth` 作廢舊世代，再停舊 supervisor 與 master，最後才起新的；舊 supervisor 不再 kill master（ctl 路徑同名，會誤殺新 master）。
- 組裝（#2553）：`mgr.New(Config{Auth, Exec, SSH, …})` 回 `(*Manager, error)`，三者必給。`Auth` 是 daemon 唯一的 `hostauth.Manager`（組裝端建、`SetExec` 也由組裝端做）；mgr 以 `hostauth.SetHooks` 掛 Replaced／Removed，同一個 hostauth 第二個 owner 回 `hostauth.ErrHooksTaken`，所以不會有第二個實例。ssh 一律走 `ports.SSHPort`（`StartMaster` 起 `-N -M` master、`Control` 跑 `-O exit`／`-O forward`），正式實作 `hostexec.SSH`；遠端 session 腳本走注入的 `Exec`。
- 背景工作只有一個迴圈 `mgr.LoopName`（`host-supervisor`）：組裝端把 `Manager.Run` 掛進 core 的 loops。`Run` 之前 `Apply` 只登記主機、不連線；`Run` 開始才為每台起 supervisor，連上後的 `HostConnected` hook 也由它追蹤；ctx 取消時收掉全部 master 並等每個 worker 與 hook 結束才返回，之後不再起新連線。
- replay／shadow：`SSH` 或 `Exec` 的 `PortMode()` 是 replay 時，mgr 不起 supervisor、不跑 ssh 與遠端腳本；主機狀態固定 `Error: mgr.ReplayError`（「shadow 模式不連主機」），`Reconnect` 立即回同一訊息（不碰檔案、不等連線，ctx 已取消也一樣），`ControlForward` 直接拒絕；Reconnect／Remove／Shutdown 的清理不刪 `.ctl`／`.sock`（不是自己建的）。
- 主機輪詢與 mgrHooks（#2553 段二，`internal/hosts/hostloops`）：`hostloops.New(Deps)` 給五個迴圈，名稱即 W0 `knownLoops` 的 W6 列：`tools-detect`（佇列式一次性偵測，對照 `tools::spawn_detect`：成功推 `HostChanged`＋`BaselineDetected`，superseded 只記 info；排隊中的同主機只跑一次）、`tools-alias-poller`（60 秒；有快取且本機或已連線才 poll，alias 集合變了才排偵測）、`host-baseline-poller`（6 小時；連著的主機排偵測）、`herdr-version-poller`（60 秒；每台各自 45 秒上限，卡住的一台不拖別台；到期或停止時取消探測並等 worker 收回才返回，取消後不再呼叫 Refresh；mgr 為 replay 時遠端主機不探測、不刷新）、`remote-perms-poller`（連上時排一次收權限，失敗或有一顆收不成就欠著、每 5 分鐘補跑；腳本逐字對照 `remote_perms.rs`）。每個迴圈 ctx 取消時等自己起的工作結束才返回，之後的請求丟棄。`hostloops.Hooks` 實作 `mgr.Hooks`：`HostConnected` 照 Rust 順序 reconcile →（成功才）relay rearm → `AfterConnect.BeforeDetect`（events global、hookrecv replay）→ 排偵測 → `BeforeTighten`（remote purge、shim refresh）→ 排收權限 → `AfterTighten`（remote guard）→ 等啟動就緒 → autostart（帶 reconciled）；`SetLocalHerdrConnected` 存在 `LocalHerdrConnected()`，供 `MgrHosts.Local`。組裝順序：`NewHooks` → `mgr.New(Hooks: hooks)` → `hostloops.New(Deps{Hosts: MgrHosts{…, Local: hooks.LocalHerdrConnected}, DetectHooks: hooks, …})` → `hooks.Attach(set)`；轉接器 `MgrHosts`、`ToolsDetector`、`ToolsAliases`、`MgrVersions` 同套件。`MgrVersions` 對本機只看自己的 `Exec`：注入的 Exec 是 replay 時本機也不探測。
- cmd 接線（#2553）：`wireHosts` 建唯一的 `hostauth`（`SetExec(c.rt.HostExec)`）與 `tools.Cache`，`wireHostConns` 組 mgr（SSH 用 `denyPort`，shadow 一律 replay）與 hostloops，把 `host-supervisor` 與五個輪詢迴圈掛進 `c.loops`。連上後的掛點由 `hostConnPeers` 轉交（`Identities`、`Events`、`Reconcile`、`RearmRelay`、`BeforeDetect`、`BeforeTighten`（remote purge）、`RefreshShims`、`AfterTighten`、`Autostart`），擁有者接好前列在 `hostConnGaps`（目前是空的；`RearmRelay` 由 `wireLifecycleRelayWatch` 接上，`BeforeDetect` 由 `wireLifecycleFinish` 接上：先重訂該主機的 events global，再重放遠端 hook spool）：未接的 Reconcile 視為失敗（不 rearm、autostart 帶 unreconciled），其餘只記 warn；`WaitStartupReady` 直接等 `c.state.Startup`。
- Hooks：`IsSharedHost`、`HostChanged`、`HostConnected`（post-connect，ctx 於斷線時取消）、`ForgetHostObservations`、`HostRemoved`、`SetLocalHerdrConnected`；app 層接線屬後續段。
- 對照表：`reports/go-p3-5b-test-mapping.tsv`（第三段起的狀態以該檔為準）。

## P3 主機連線（P3-5b 第三段，`internal/hosts`、`internal/hostbaseline`、`internal/hosts/mgr`）

- `hosts.ShLocal`／`ShLocalStdout`：本機 `/bin/sh -c`，獨立 session（Setsid）；逾時整個行程群組 SIGKILL，並保留逾時前已讀到的 stdout／stderr（issue #870）。非 unix 為 fail-closed。
- `hosts.RunWithStdin`／`RunScriptOverStdin`：script 走 stdin，寫入與等待共用同一個 timeout（#282）；寫入失敗不算錯，看 exit status／stderr 才是原因。
- `hosts.RemoteCanonicalDirScript`／`ParseCanonicalDir`／`RemoteCanonicalDir`：`cd -- … && pwd -P`；含換行或控制字元回錯（不截斷），尾端空白保留。傳輸以注入的 exec 函式取代，不綁 ssh。
- `hostbaseline.Gate`／`Record`／`AllApplied`／`Auto`：host_baseline 自動補齊的狀態機（MaxFailures=3，退避 5 分、30 分；計畫變了重置），每台一把鎖（`TryLock`）。
- `mgr.RefreshVersion`／`VersionSummary`：herdr 版本的 app 層刷新。先量前值、ping、再確認 fence 仍是現在那台（已被換掉就丟棄，不寫進新主機的快取），有變才推 `HostChanged`。
- P3-5b 第二段兩個 partial 缺口已補：`disconnected_since` 只記第一次斷線（測試直接驗證）；重連後不回傳舊錯誤（測試驗證）。`ssh_put` 父目錄連結拒絕原本已在 `SSHPutScript` 內，補上對應測試。
- `hostbaseline.Plan`／`Outcome`／`ApplyRun` 是 `hosts/baseline` 同名型別的別名、`SyncMode` 是 `config.HostBaselineSyncMode`，只有一份。Rust `plan`／`manifest`／`apply` 的測試尚未轉譯（#2564 階段內不寫測試）。

- master 生命週期的競態已修：`startMaster` 在 spawn 前、掛上 master 後、ping 成功後都檢查 ctx，取消時只殺自己這顆 master（`killOwnMaster`，不碰 ctl 路徑，避免誤殺同名的新 master）；`killMaster` 只等行程結束，不等 stderr EOF（ProxyCommand 可能持有 stderr），kill 後關閉 stderr 讓 logger 收尾。

### 本段刻意不做（等接線階段）

- `Hooks` 的組裝：daemon 由 W6 的 `hostConnHooks`（`wire_hosts_conns.go`）提供，`IsSharedHost`、`HostChanged`、`ForgetHostObservations`、`HostRemoved` 轉給 `hostEvents`（見上方 W6 段）；套件內測試用 `NopHooks` 或 recorder。
- `herdr_version` 的 `refresh_all`（逐台 `PROBE_BUDGET` 並行）與 poller，以及 `probe_herdr_cli` 的接線（`#1302` 測試歸此）。
- quota 清除、baseline 與 shim incident 的清除（`forgetting_*`），歸 app 層 `ForgetHostObservations`。
- redactguard：本段新增的型別（`LocalRun`、`StdinRun`、`RemoteCanonicalDir`）只帶本機命令輸出與路徑，沒有憑證；`HostCfg` 也不含憑證。若接線時把 ssh_opts 或 token 放進這些結構，需補登記。

## P3 主機 CRUD 與 baseline 補齊（#2481，`internal/api/hostcrud`、`internal/hosts/baseline`、`internal/hostbaseline`）

- 路由（群組 `hostcrud`，user-only）：`POST /api/hosts`、`DELETE /api/hosts/{name}`、`POST …/reconnect`、`POST …/tools/refresh`、`GET …/baseline/plan`、`GET …/baseline/backups`、`POST …/baseline/apply`、`POST …/baseline/restore`。`hostcrud.Bind` 之前一律轉 Rust。
- 宣告檔與模板：`internal/hosts/baseline/assets/` 是 `ops/host-baseline/` 的副本（go:embed 出不了 module），改來源後在 godaemon 跑 `go generate ./internal/hosts/baseline`。解析守門與 Rust 同一套（安全字元、相對路徑、釘版不收浮動參照、codex 的 model／effort／service_tier 拒絕），壞的宣告檔回「未知」，不 panic。
- `BuildOn`／`Prepare` 各擋一次 codex 禁寫鍵。`plan_rev` 是動作清單照 serde 序列化後的 `ShortHash`，與 Rust 同值，兩邊可以互相接手同一份計畫。
- 腳本：`commonSh`、`applySh`、`restoreSh` 等由 Rust 字面值機械抽出；只在主機上讀寫，輸出只有 `AM_BA`／`AM_BR`／`AM_BK` 標記行。
- `hostbaseline.New(Deps)`：注入唯一的 `hostauth.Manager`、`ports.HostExecPort`、`tools.Cache`、config store、`baseline.Cache`、`Auto`（手動 apply／restore 與自動補齊共用每台一把鎖，拿不到回 409 `sync_busy`）。腳本一律在 `RunIfCurrent` 裡跑（60 秒，有安裝動作 900 秒），主機已換回 409 `host_superseded`；遠端加 `remote_path` 前綴、非 0 結束算失敗，本機只看輸出。手動補齊與還原一開始跑就與請求脫鉤：頁面關掉時腳本、結果解析與重新偵測照樣做完，仍受同一個時間上限約束。
- `Service.Detect` 實作 `hostloops.Detector`：探測腳本後面接 baseline 腳本，成功才寫 `baseline.Cache` 並推 `ops_alert`；失敗只標 `failed_at`／`error`、保留舊結果並推 `host_changed`。要有 baseline 資料必須用它，不能用 `hostloops.ToolsDetector`（那個只跑工具探測）。
- `Service.AfterDetect` 對應 `host_baseline_auto::after_detect`：接在 `BaselineDetected`；失敗照 5 分、30 分退避，等待中的重試由 `ports.BgTasks` 追蹤，關機即取消；已經開始跑的腳本不隨關機取消（同 Rust），由 `Background.WaitFor` 的 30 秒總時限約束。
- 主機相關套件（`hostcrud`、`hostgh`、`hostchain`、`hostherdr`、`hostupdate`、`hostidentity`、`hostlogin`、`cclass`）的 JSON body 一律用 `axumjson.Body`／`OptionalBody`，拒收由 `axumjson.WriteRefused` 寫出：415、400、422 是 `{"error":"bad_request","message"}`，413 是純文字，原文照 axum；`POST /api/hosts` 的 `confirm` 與 `DELETE /api/identities/{name}` 的 `host` 用 `axumjson.Query`，重複時 400。body 錯誤早於 handler 內的使用者檢查，晚於授權層。只有讀 body 途中斷線才轉 Rust。
- 組裝（`cmd/agents-managerd-go/wire_hosts_baseline.go`，已接）：`hostcrud.Bind(hostcrud.Env{…}.WithBaseline(svc))`；`Deps.ToolsInstalled` 在工具偵測成功後呼叫（Rust `host_tools_installed`）；`Service.DetectTools` 給 `toolinstall`；`Service.View` 給 `host_changed` 的 `baseline`，`baseline.Cache.Forget` 接 `ForgetHostObservations`。

## hookrecv 測試轉譯對照（2447k，`reports/go-p3-2447-hookrecv-test-mapping.tsv`）

Rust `daemon/src/lifecycle_tests/hookrecv/` 共 80 條：已轉譯 62、近似 7、待接線 11。待接線是 Go 尚未實作的行為，不是測試缺口，接線時照下列約束做：

- grok 與 claude 的撞限比較（claude 同 Rust 0afca584b；遠端 claude 以 daemon 收到 Stop 的時刻當觸發時間，遠端 grok 不清）：hookproc 只請求 `clear_limit`；「撞限晚於送出」與「同帳號別顆 bot 的撞限」由 Host（`ClearLimitHitOlderThan`、帳號額度）比較，接線時在 Host 端補測。
- codex limit 依身份（`codex:<identity>`）清限：屬 turnclose，待接線。
- codex PreToolUse 攔截日誌：`LogToolBlocks` 已有單元測試；turn 收為 completed 需要本機 codex home（`LocalCodexHome`）與 rollout 檔，hookproc harness 尚未提供。
- api_error 續行：畫面補讀（`capture_after_stop_failure`）與續行提示（`api_error_nudge`）Go 尚未移植；永久性與額度類失敗不續行、不補讀，已轉譯。
- durable HTTP 接收端：授權、410、provider 比對、StatusLine 分流與 200／503 對應已是純決定（`hookrecv.AdmitHook`、`PersistStatus`）；`POST /hook/{provider}` 路由掛載與「寫入完成才回 200」的接線待接線。收件匣去重與重送見 `hookinbox` 測試。
- api_error 續行：畫面補讀（pane capture＋計時）與續行佇列屬 I/O 與排程，非純邏輯，Go 只有 `hookproc` 的 `AfterAPIStopFailure` 介面，實作待接線。
- resume 不一致的可見系統訊息：`ContextLost` 呼叫已斷言，訊息文字需與 Rust 相同，待 Host 端接線。

### P3-4f 第一段：`apibot/runtime`（#2482）

| Rust | Go |
|---|---|
| `runtime.rs` 的 `bot_admission`／`admission` 鎖（`Weak<AsyncMutex>`） | `gateTable`：引用計數的 channel 鎖，等待可被 ctx 取消、歸零就從表裡刪除；固定先取 bot 鎖再取 run 鎖 |
| `ApiBotRuntime` 的 `controls`／`sessions`／`explicit_quarantine`／各種 note 表 | `Runtime` 單一 `mu` 守所有表（Rust 是多把鎖，`clear/finish_explicit_retire` 本來就依序全拿）；note 合併成每個 turn 一筆 `turnNotes` |
| `stop_proof`、`cancel_and_join_core`、`interrupt_turn`、`live`、`has_live_turn` | `StopProof`、`CancelAndJoin`、`InterruptTurn`、`Live`、`HasLiveTurn`；錯誤用 `stop.APIError`（Busy／IdentityMismatch／Unconfirmed／Upstream） |
| `own_ticket_inner` 的 join 與 shutdown 逾時、`owner_exited`／`finalized` | `Install` 啟動 `own`：join 結果進 `joinCell`；shutdown 後 `ShutdownJoinTimeout` 內沒 join 就是 `TimedOut`；owner 的 `OnJoined` panic 也會設 `ownerExited`，但不留 proof |
| `native_start_guard`、`retention_guard`、`explicit_retire_guard`＋`begin/clear/finish_explicit_retire` | `NativeStartGuard`、`RetentionGuard`、`ExplicitRetireGuard`＋`Begin/Clear/FinishExplicitRetire` |
| `startup_guard`／`startup_allowed`／cursor 安裝 | `StartupGuard`／`StartupGuardMatches`／`InstallStartupCursor`／`UninstallStartupCursor` |
| `startup_gate.rs` `Gate::barrier` | `StartupGate.Barrier(ctx, StartupSteps)` |
| `map_runner_result`／`limit_stop_reason`／`hourly_fuse_for`／`turn_deadlines`／`await_runner_deadline` | `MapRunnerResult`／`LimitStopReason`／`HourlyFuseFor`／`TurnDeadlines`／`AwaitRunnerDeadline` |
| `ConfigKeySource`、`Events`／`SweeperEnv` 實作、`ApiBotPort` 的 stop 面 | `ConfigKeySource`（函式注入）、`Events`、`SweeperEnv`、`APIBots`（實作 `stop.APIBots`） |

- registry：`core.ErrIdentityMismatch`、`TurnOutcome`／`RunStopJoin` 的唯讀存取。`StopAndJoinRun` 的 admission 約束由 `Runtime.StopProof` 負責（先持 bot＋run 鎖才呼叫，NoLiveRunner 才有意義）。
- 原因字串一律由 `core.FormatHTTPFailureReason`／`FormatStreamAbortReason`／固定代碼組成，不用 `err.Error()`；外來錯誤一律是 `api_invalid_request`。
- shortcut：身分標記用 `*tag`（非零大小，指標相等才代表同一筆 control；零大小型別的指標可能相等）；`Install` 目前把 `OnJoined` 當成 completion owner 與 session cursor 發佈的唯一掛鉤，真正的 settle 迴圈在第二段。
- 尚未移植：`spawn_with_dependencies_body`、`production_dependencies`、`settle_joined_completion`（含 backoff／fence／probe）、`restore_startup_cursor_body`、`startup_recovery`／`startup_abandonment`／`startup_history`、`native_start`／`native_prompt`／`native_resume`／`same_run`／`explicit_retirement`（之後各段已補，見下）。逐條 Rust 測試的狀態見 `reports/go-p3-4f-test-mapping.tsv`。

### api/core 接線（W7，#2527，`wire_api.go`）

- `wireAPI` 組 `api/core.Runtime` 並呼叫 `Configure`：`Store`＝共用 shadow store，`Inbox`＝`hookinbox.Inbox`，`Locks`＝`c.rt.BotLock`，`Emit` 發到 `c.bus`；`Views`＝`stateview.Views`、`Relocator`＝`projectrelocate.Relocator`（`LocalHome` 用使用者家目錄，`FleetOperators`／`Remote` 未接走保守路徑）、`Projects`＝`c.projects.hooks`（`wire_projects.go`；Relay 用 `c.api.relay.deps`，Reconcile 在 `reconcile.Runner` 建好前回 `ErrReconcileNotWired`）。
- 依賴還沒接上時，各轉接在呼叫當下一律回 `apiPortMissing` 的 `LcError{LcUnavailable}`，body 與 api/core 的 `notWired()` 同形（`error=unavailable`、`reason=not_wired`、`what`、`retryable=false`），HTTP 為 503＋`Retry-After`，不回成功、不回 502。
- 寫入與按鍵類 port（`wire_api_lifecycle.go`）：只持有 `*core` 的薄轉接，接到 `c.lcRun.stop`／`start`、`c.lcSend.send`、`c.lcTurn.keepWarm`。呼叫當下先依 bot kind 查 `c.lcSend.send.Missing()`、`c.lcRun.peers`、`c.lcRun.auth`、`c.events.project`，這條路徑用得到的缺一項就回 503 not_wired（`what` 為缺項，例 `lcRun.peers.Messages`），在寫 DB 或送鍵之前擋下；依賴補齊後自動開通，不必改這個檔。
  - 沒有外部依賴、現在就可用：SendQueuedNow、SendKeys、不記訊息的 send_text、login、claude／grok 的 compact、終端讀取、草稿讀取（agy 要 `AgyDialog`）、附件（影子模式使用 `ShadowAttachments`）。
  - Suggest（`wire_api_suggest.go`）：`c.api.suggest.store` 是 core 唯一一顆 `promptsuggestion.Store`，同一顆接給 `Runtime.Suggest`、`c.lcRun.peers.PromptSuggestion`（`/api/state` 與 bot_status 的投影）與 `c.events.in.Prompt`（run 離開 idle 的 Forget、idle 邊的 OnIdle）。30 秒巡邏的 `ObserveSweep` 與 `RetainRuns` 等 `events.in.ObserveRunScreen`／`RetainRunState` 掛上。
- `GET /api/state`（`wire_api_state.go`）：`apiStateSources` 同時是 `stateview.Sources` 與 `BaselineSource`，只持有 `*core`，每個方法在呼叫當下才讀欄位，`wireAPI` 之後接上的也生效。第一步 `Config` 先查 `missing()`，只要有一項沒接，整條回 503 not_wired，`what` 為 `stateview.Sources: <缺項, …>`，不拿 nil／false／空清單充數。bot 視圖同樣由整份 state 裁出（含 `update_chains`、`codex_reset`、`github`、`limit_hit`），所以也一起擋。
  - core 還沒有實例的來源由 `c.api.state`（`apiStateInputs`）接收：負責的接線在自己的 `wire*` 指派一個欄位，缺項自動消失；早於 `wireAPI` 指派的值會保留。`policy_rev` 直接呼叫 `runtimeoverlay.PolicyRevNow`，`low_priority` 讀 poller 寫入的 `lowpriority` 狀態，`agy_waiting` 由 `c.agyWaiting`（`wire_api_state_agy.go`）讀唯一的 agybusy tracker 與 `send.Held`。
  - 各項的負責單寫在 `missing()` 的 `owner`。
  - `codex_reset`（`internal/codexreset`、`wire_codex_reset.go`）：啟動時讀資料目錄的 `codex-reset.json`（與 Rust 同格式，影子模式讀寫影子目錄），之後每 30 分鐘抓一次；成功才原子寫檔、換快照、發 `codex_reset_updated`，失敗只記 warn、沿用上一份。影子模式的 HTTP 走 `c.deny` 一律拒絕，所以沒有檔案時固定回 `null`。公告網址自帶 WHATWG 正規化，只收 https 的三個已知網域；非 ASCII 網域不做 IDNA，直接換成來源首頁。
  - 設定（`create_request_id`、`auto_low_priority`、`identities`、`host_baseline`、送出插話的兩個開關）一律讀 `c.hosts.cfg`，影子模式那是 `c.shadowRoot` 裡的複本。
  - 與 Rust 的差異：`limit_hit` 逐顆呼叫 `TryLimitHitForBot`（Rust 批次版與單筆版結果相同，批次只省查詢，也多了補寫失敗 5 秒內不重試）；影子的 herdr shim 讀 `c.shadowRoot` 底下的 bot 目錄，那裡沒有檔案，有 run 的本機 bot 會判成陳舊（`role_pending`），影子比對要排除。
- ConfigWriter（`Config`，#2527 B1，`wire_api_config.go`）：薄轉接到底層 `c.hosts.project`（`projection.Service`，core 唯一一顆，呼叫當下才讀），11 個方法全接（建／改／刪專案與 bot、BotEntryJSON、成員進出與 fork_from）；projection／configcheck 的錯誤轉成 api/core 同名型別，`ErrConfigChangedOnDisk` 保持 `errors.Is` 可辨識。Hosts 仍不給替身、留 nil：handler 既有的 nil 守門直接回 503 not_wired（`what=projects` 等）。給替身會讓錯誤走 `cfgErr`→`up()` 變成 502，`RemoteCanonicalDir` 的 `known=false` 還會被誤報成 404 host。
- `Agents`（`apiAgents`）在呼叫當下讀 `c.rt.ConfigReader` 的 `AgentsFresh`；讀不到就回錯，帶 `reply_quote` 的 prompt 不會用預設時區寫出引用標籤。
- Recheck（#2543，`wire_api_recheck.go`）：入口在 `internal/runners/recheck`（一顆 bot 同時只判一次、鎖探測、遠端 hook 收取、等 hook 收件匣、reconcile、補 progress poller、判定、composer 警示與佇列排程），畫面觀察與判定沿用 `internal/lifecycle/recheck`。`c.api.recheck.warnings` 是唯一一顆 `ComposerWarnings`，同時接給 `c.lcRun.peers.ComposerWarning` 與 `c.lcSend.peers` 的 Mark／Clear；`Retain` 等 `events.in.RetainRunState`。bot 與 run 的檢查照 Rust 先回 404／409／422，之後才查依賴（`recheckEnv.Ready`），缺一項就回 503 not_wired，這時還沒寫 DB、沒送鍵。`ports.HerdrPaneInfo.AgentStatus` 是為它新增的：判定要的是 `pane.get` 的狀態，不是 `agent.get` 的。
- `/relay/*`（#2544）歸 core 群組，依賴缺時轉 Rust（見下一條）。
- relay 相關 port（#2544，`wire_api_relay.go`）：`c.api.relay.deps` 是 core 唯一一顆 `runners/relay.Deps`，同時給 `Runtime.Relay`、`Followups`、`relaypolicy.Deputy` 與 `expertcluster.Deputy`；`c.api.relay.watch` 是唯一一顆 `live.Relay`（對應 Rust `relay_watch.rs`）：每條盯梢是 `c.rt.BgTasks` 上名為 `relay-watch` 的背景工作，關機時停並等它收尾；`wireLifecycleRelayWatch` 登記開機步驟（順序 120）與 `hostConnPeers.RearmRelay`，兩處都只呼叫 `RearmHost`，同一回合不會開第二條；`agentrelay.Store` 單一實例放 `c.lcObs.peers.relays`，announce 與 hook 認領共用。晚接的依賴由轉接型別的 `RouteGap(路由)` 在請求當下回報，缺就由 api/core 整條轉 Rust：`/api/relay/resolve` 等 quota.Store 與 reconcile.Runner；`/relay/spawn/{begin,finish,abort}`（permit 在行程內，三條同進退）等 `c.api.relay.notePurpose`（reconcile.PaneScan）、StartPreflight、models-refresh 迴圈；`/relay/spawn/claim` 等 reconcile.Runner；`/relay/pane` 等 reconcile.Runner 與 notePurpose；`/relay/announce` 等 ArmProgress 與 SweepDeadPanes。`/api/relay-requests` 與 `/relay/kids` 已由 Go 回。`Ledger`＝`ledger.DeputyLedger`；`APIBots` 在 core 沒有可接的實例，呼叫一律回 not_wired。
- relay 週期清掃（#2564 S7b，`wire_relay_sweep.go`，`wireRelaySweep` 排在 `domains` 最後）：指派 `c.lcRun.peers.SweepChildDone`，照 Rust `s6_l::sweep_child_done` 依序跑 `ChildDoneSweep`（child_done）→ `Sweep`（relay_requests，含 followup）→ `DeputySweep`（relay_deputy）→ `c.projects.sweepReminders`（ledger_reminders）。各段自己記錯誤、不回傳，前段失敗不擋後段。
  - 用的就是 `c.api.relay.deps` 那一顆，不另建 `relay.Deps`；鎖（`c.run.relayLocks`）、閘（`c.run.spawnGate`）、收件（`c.lcRun.run.Inbox`）因此與路由同一份。
  - 送出前先過與 `POST /api/bots/{id}/prompt`（`queue_if_busy`）同一道依賴檢查。依賴沒接齊時回 `relay.ErrNotWired`：`relay_requests` 不加 `attempts`、不標 `failed`、不發告警，child_done 不記失敗 turn，留到下一輪。其他送出錯誤照 Rust 計次。
  - 還沒有來源的依賴登記在 `pendingRelaySweepInputs`（目前是空的），啟動時核對。目標是 API bot 的請求走 `c.apibot` 的三個 port，缺依賴時維持 `pending`；上限設定讀不到時先維持 `pending`，從第一次讀不到起算 10 分鐘仍讀不到就由 `relay.CapUnreadable` 標 `failed`（`relay.CapUnreadableFailReason`，SPEC 顧問派工那段，#2576）。
- `GET /api/bots/{id}/pending-question` 的四個依賴（`wire_api_pending.go`，#2502）：單一實例放 `c.pending`（`remote`＝`pendingquestion.Remote`、`rollouts`＝`remoterollout.Reader`、`codexAsync`＝`codexasync.Observer`、`judge`＝`judge.Service`），之後的 survey-watcher、events、judge 接線取用這幾顆，不另建。主機、session、身份直接用 `c.hosts` 的實例；路徑守門是 `c.lcObs.roots` 的同一份 `LocalTranscriptAllowed`，只把身份來源換成 `c.hosts.identities`。影子模式不給使用者家目錄：本機 transcript 守門一律不過、本機 codex rollout 一律讀不到（前者回 null，後者只回畫面題數）；遠端走拒絕埠，同樣降級；judge 金鑰不讀，所以只會回已存的建議、不會新問。
- HookSink（`apiHookSink`）：`OfferStatusline` 在收到 hook 當下才查 `c.events.runtime`（`wireAPI` 早於 `wireEvents`，events runtime 要等 pendingEventInputs 清空才建），有就交給 `SubmitStatusLine`，沒有就 `slog.Warn` 記下丟掉的那筆，不靜默。`WakeInbox` 不動作：hook 已寫進 durable 收件匣，events worker 每 5 秒（`hookPollEvery`）輪詢，少了喚醒只是延遲，不會漏。

### `GET /api/session`、`GET /api/healthz`、`/api` 未知路徑（#2564，`internal/api/core/session.go`）

- 兩條都歸 `core` 群組、不經 `/api` 驗證層。群組沒開、`api/core` 沒有 `Configure`（不帶 `--shadow-db` 時都是）就轉 Rust。`/healthz` 是另一條，不看 DB。
- session：帶 bot／child／service 六個 header 任一個就 403 `user_only`（帶 child header 的在 `deps` 就轉 Rust，答案相同）；再看 `access.CallerIsLocal`，不是就 403 `non-local request`；`deps.Deps.UIToken` 或 `Runtime.Port` 沒有值回 503 `not_wired`。Go 只讀既有的 token，不會產生新的。
- `access.CallerIsLocal` 讀 `access.Guard` 記在 context 的真正 client 位址：從 loopback 進來又帶對 gateway secret 的，照 Rust `client_peer` 用 `X-AM-Client-Addr`，解析不了當遠端。**沒有經過 `access.Guard` 的請求一律拒絕**，所以之後對外 listener 的 handler 也要包在 `access.Guard` 裡，只包 `extaccess.Guard` 拿不到 token。
- healthz：對 `Runtime.Store` 的池做 `SELECT 1`，最多等 2 秒，不代表 Rust 還活著；寫入前的就緒探測仍直接問 Rust。
- `server.APIRouteNotFound(next)`：`/api` 底下回 Rust 的 404 `{"error":"not_found","what":"route"}`，其餘交給 `next`。與 Rust 並存時未登記路徑照舊轉 Rust；影子（Standalone）模式由 `shadowFallback` 掛上，未登記的 `/api/…` 回這條 404、非 `/api` 的未知路徑非 GET/HEAD 回 405（Allow: GET,HEAD）。
- 路徑對、方法不對的 405 由共用路由層統一回（`internal/routes` 先以只有路徑的 mux 找最具體 pattern，`internal/deps` 的 hook 判斷）：`/api` 底下先過 auth（含 agm gate 對該路徑任何未登記方法）才回 405，body 空、Allow 照登記順序組（GET 帶 HEAD）；只有該路徑每個已登記方法都由 Go 服務、且不在 Rust 專屬清單（目前只有 `PUT /api/build/remote`）才由 Go 回，否則原樣轉 Rust。靜態段優先於參數段（如 `PATCH /api/bots/update-restart` 不會落到 `{id}`）。

### apibot 接線（W4，#2523，`wire_apibot.go`）

- `c.apibot`：`StartupGate`、`Runtime`、`Recovery`、`turnenv.Env`、`preflight.Preflight`、`Production`（正式 `SpawnPorts`）、`Native`、`runner.Sweeper`、`Retention`、給 lifecycle stop 用的 `APIBots`（`c.apibot.stop`，由 W1A 的 lifecycle run 取用）。
- 啟動序：`apibot-startup-barrier` 是 order 20 的 recover step（Rust `serve.rs` 在 HTTP 503 之後、reconcile 之前）。barrier 要求 `state.Startup` 尚未就緒，否則判 `api_startup_not_exclusive` 並隔離，一次開機只判一次。
- 迴圈：`apibot-retention`（`Retention.Loop`，第一次掃描在一小時後，之後每小時 `RetentionScanOnce`，#2516）、`apibot-sweeper`；`native.Close` 掛 `c.onShutdown`。
- `internal/apibot/runtime.Production`：`Plan`（validated_turn、限制、系統提示、附件、每小時保險絲）、`VerifyProof`、`AdmitNativeDelivery`、`FailPendingTurn`；`ComposeSystemPrompt` 對應 `prompt.rs`。環境由 `runtime.TurnEnv` 提供。
- `internal/apibot/turnenv.Env` 是 `TurnEnv` 的正式實作：限制與 key source 讀 `config.Config`（`[claude_api.api_bot]`／`[openai_api.api_bot]`），本機工具 `tools.NewLocal`、遠端 `tools.NewRemote`，附件走 `api/misc.ReadAttachment`。
- `internal/apibot/tools.Local`（Rust `LocalTools`）：編輯器在開啟時釘住工作目錄 fd，每層 `openat(O_NOFOLLOW)`，只改單一連結的一般檔；列目錄每批 256 筆邊讀邊累計，超過輸出上限就停（Rust `editor.rs` 逐筆累計）；工作目錄 fd 由 `Local.Close` 釋放：`turnenv` 的工具組實作 `io.Closer`（可重複呼叫），`Production.Plan` 失敗時、`spawn` 在交給回合任務前失敗時、回合任務結束時各關一次，不靠 GC；bash 經 `ports.SandboxExecPort`（bwrap 參數在 `hostexec/sandbox_linux.go`），先過 kill guard 與 64 KiB 上限才進沙箱。非 unix 平台一律拒絕。
- 晚綁定的輸入（`c.apibot.peers`，別的領域還沒進 core 前維持未接線、一律 fail-closed，`apibotPeers.missing()` 列出還缺哪些）：`Stop`（W1A 的 `stop.Service`，已接；未接時 `StopBotLocked`／`BeginStop` 回 `upstream`）、`AgentMD`（W1A 的 `setup.Deps.LoadAgentMD`，已接；未接時組系統提示回 `upstream`，回合不送出）、`Messages`（`c.lcPoll.messages`，已接；未接時 `message_added` 不送、記 warn）、`Auth`（W6：`hostauth.Manager` 的 `Resolve`／`IsCurrent` 加 hosts/mgr 的實際連線 `ConnectedAt(fence)`，該世代的 run 已連線才算；未接時遠端專案視為未登記）。遠端主機只呼叫一次 `Resolve`，RemotePath 與 fence 同取自那一代；「已連線」每次重查「仍是目前世代且該世代已連線」，只登記未連線回 known／offline（Rust `is_connected()` 初始 false）。事件走 `apibotSink`，每次呼叫才讀 `c.rt.EventSink`／`TurnEvents`（W8），沒接上回 unavailable。
- 設定讀 `c.hosts.cfg.Get()`（同 Rust `cfg.get()`，手改檔案要重啟或下一次 API 寫入才進來）。
- 其餘待別的單（`apibotGaps`）：shadow 的 `HostExec` 沒有沙箱，本機工具一律拒絕；bot 的 `web_search`／`web_fetch` 設定預設值（#2534／#2510）。
- 派工用的三個 port（`wire_apibot_ports.go`，#2542）：`c.apibot.apiCap`（總花費上限）、`apiStart`（`peers.StartAPIBots` 用同一顆）、`apiPrompt`（`runtime.Prompter`），`relay.Deps.APIBots` 也轉到這三顆，`c.lcSend.peers.APINativePromptTTL` 用同一顆 `apiPrompt`。每次呼叫先查 `apibotPortGaps()`，缺任何依賴就回 503 `not_wired`、不寫資料；`RouteGap` 讓路由在寫入前先知道缺什麼。上限設定檔不存在、空白、讀不到或解析失敗時一律拒絕，不當成沒有上限。對外 HTTP 仍是拒絕埠。

### StartPreflight 正式實作（#2514，`internal/apibot/preflight`）

`runtime.StartPreflight` 的正式實作；`Native.dependenciesReady` 的流程（gate、bot／project 檢查、預留門檻）仍在 `apibot/runtime`。接線在 `wire_apibot.go`（W4）。

| Rust 來源 | Go | 語意 |
|---|---|---|
| `am-config/src/api_bot.rs`（`ApiBotCfg`、預設值、`validated`、`ValidatedLimits`） | `config/apibot_limits.go`（`APIBotCfg`、`DefaultAPIBotCfg`、`Validated`、`APIBotLimits`） | 邊界與錯誤訊息逐字；`[claude_api.api_bot]` 掛在 `ClaudeAPICfg.APIBot` |
| `am-config/src/openai_api.rs`（`OpenAiApiBotCfg`、`validated`） | `config/openai.go`（`OpenAIAPIBotCfg.Validated`、`Config.OpenAIAPI`） | 沒設單回合上限＝`i64::MAX`；0 無效。只解 `enabled`／`key_file`／`api_bot`，餘額與語音欄位未移植 |
| `runtime.rs::native_start_dependencies_ready` 的設定分支 | `Preflight.Limits` | openai：`openai_not_configured`／`api_bot_config_invalid`；claude：`api_bot_disabled`／`api_bot_turn_cost_cap_missing`／`api_bot_config_invalid` |
| `app.hosts.get(host).is_some_and(is_connected)` | `Preflight.HostConnected`（`Hosts.Lookup`） | 沒登記或沒連線都算離線 |
| `native_bwrap_available`、`bwrap_userns_works` | `Preflight.SandboxAvailable` → `hostexec.Port.SandboxInstalled`／`SandboxUserNamespace` | `/usr/bin/bwrap` 是一般檔且有執行位元；`--unshare-user --ro-bind / / /usr/bin/true`、空環境、5 秒；非 Linux 一律 false |
| `production_dependencies`（`LocalTools::new`／`RemoteTools::new`）＋`ConfigKeySource`／`OpenAiConfigKeySource` | `Preflight.KeyReady` | 先驗工作目錄（`api_bot_workspace_unavailable`）才讀 key（`api_bot_key_unavailable`）；key 經 `runtime.ConfigKeySource` 取成 `runner.Secret`，檢查後立即清零 |
| `lifecycle::start::bot_cwd` | `preflight.BotCwd` | bot 的 cwd 去空白後非空就用，否則專案路徑 |

- key 不外洩：`Preflight`／`Deps` 的 `String`／`GoString`／`LogValue` 固定字串；拒絕時不記 log、不帶路徑與底層錯誤文字（測試以 sentinel 掃 log 與格式化輸出）。
- 設定解碼：BurntSushi 會把負整數塞進無號欄位，Rust 會拒絕整份設定；`config.decode` 對兩個 `api_bot` 段的負整數回錯（`total_cap_usd` 除外，Rust 接受整數轉浮點）。
- 已知差異：
  - `KeyReady` 重讀一次設定（port 只傳 `StartLimits` 兩欄）。兩次讀取之間設定被改成無效時，Rust 會用舊限制建工具再因 key source 驗證失敗回 `api_bot_key_unavailable`，Go 同樣回 `api_bot_key_unavailable`。
  - 設定讀取失敗（Rust 的 `cfg.get()` 不會失敗）：`Limits` 回 `api_bot_config_invalid`，`KeyReady` 回 `api_bot_key_unavailable`。
  - 本機工作目錄：Rust `canonicalize`＋`File::open`＋`is_dir`；Go `Canonicalize`＋`Stat().IsDir()`，不實際開目錄（daemon 讀不了自己的工作目錄不是實際會出現的狀況）；相對路徑 Go 一律拒絕（Rust 以 daemon cwd 解析）。`LocalTools` 本體尚未移植，這裡只做建構時的檢查。
  - key 檔上限 1 MiB（`keyfile.Store`，Rust 無上限）。
- 接線條件：`Deps.Config` 要給完整 `config.Config`（`ports.ConfigSnapshot` 沒有 `api_bot`／`openai_api`）；`Deps.ReadKey` 用 `keyfile.Store.ReadKey`；`Deps.Sandbox` 用正式 `*hostexec.Port`；`Deps.Hosts.Lookup` 回（有登記、已連線）。

#### explicit retire 的 retention 證明：批次與逾時（#2514 核對）

- 批次與上限與 Rust 相同：每頁 `LIMIT 64`、以 `turn_id` 游標續讀、第 4097 筆回 `api_retention_evidence_bound`（`RetentionProve` 對 `retention.rs::prove_body`）。
- 逾時：Rust 的 `begin_write` 交易沒有時間上限。Go 的寫入交易預算掛在每個 DB 的寫入通道上，預設 2 秒（`db.writeTxBudget`），`db.SetWriteTxBudget(db, d)` 可改，`d<=0` 不設上限（與 Rust 相同）；`db.WithWriteTxBudget(ctx, d)` 仍可逐次覆寫。預設保留 2 秒是為了 Go 與 Rust 同寫一個檔時不讓 Go 的長交易卡住 Rust（見 P2-0a 壓測）；Go 成為唯一寫入者後由接線改成 0。建置機實測 4096 筆收據（上限）的整輪 retention（證明＋刪除＋commit）：非 race 36–58 ms，`-race` 2.0–2.7 秒，所以只有 race 測試要用 `db.WithWriteTxBudget` 放寬。預算是否觸發以交易 context 的 cause 判定（`context.WithTimeoutCause`），父 context 在預算觸發後才取消也仍算預算逾時；父 context 自己先到期或取消則照原錯誤回傳。超過預算時錯誤只可解開到 `db.ErrWriteTxBudget`、`context.DeadlineExceeded` 與交易內錯誤裡的 SQLite driver 錯誤（`*sqlite.Error`，唯一鍵等錯誤碼照 Rust 仍可判讀，例如 start 的 409、owed 的收成 failed），其餘交易內錯誤只留文字：期限到時 `database/sql` 自己回滾並丟掉 driver 的回滾錯誤，回滾是否成功無從確認，不能讓呼叫端把交易內的延後哨兵當成無害結果。
- 預算在證明或刪除途中用完：`RetireStorage`、解除 quarantine、session 保留，可重試（與 Rust 的 `E::Storage` 路徑相同）。
- **待修（`apibot/runtime/retire.go`，4f 作者的檔）**：交易開不起來（`BeginTx` 逾時或失敗，`fn` 沒被呼叫）時，Go 走到 commit 失敗的 readback 分支，回 `RetireUnconfirmed` 且 **quarantine 不解除**；Rust 在 `begin_write` 失敗時 `clear_explicit_retire` 並回 `E::Storage`。修法：記下 `fn` 是否進入過，未進入就清 quarantine 回 `RetireStorage`。

### P3-4f 第二段：完成結算（#2482）

- `Runtime.Settle`＝`settle_joined_completion`：每圈先取 run admission 鎖再儲存；`ErrRetryable` 只在 owner 已不在時結束（`retireStale`）；`ErrAmbiguous` 走 probe（Applied→取得 commit、Pending→重試儲存、Stale→fence 後結束、其他→只讀輪詢直到有證明，不再重新儲存）。退避 25 ms ×3 次後 1 s 起倍增、上限 30 s，shutdown 或 ctx 取消立即結束，且等待期間不持任何鎖。
- 最終文字超過 `MaxTextBytes` 時不進儲存（fail closed）；非 Completed、或沒有文字一律存失敗收據。
- `OwnerOnJoined` 是 `own_ticket_inner` 的結算後段：取 note、結算、發 message／turn 事件、狀態回 idle、依序補 compaction／模型切換／失敗／上限／時限通知；只有「乾淨 join＋游標已發佈＋非 shutdown」才回 `Finalized`。`PublishOnlyOnJoined` 對應沒有 owner 的路徑（只發佈 session 游標）。
- 儲存層以 `CompletionStore` 介面注入（`DBCompletionStore` 為正式實作），測試用腳本化假實作注入 Retryable／Ambiguous／probe 序列。
- 最終文字通道必須由 runner 任務關閉或送出，owner 才不會卡住；這個約束留給 spawn 主體段落。

### AnthropicProvider 與報價（P3-4e 續段）

| Rust | Go |
|---|---|
| `anthropic.rs` `AnthropicProvider`（`new`、`encode`、`send`、`running_cost_microusd`、`usage_problem`、`definitive_rejection`、`invalid_content_reason`、`checkpoint_matches_model`、`quote_provider`） | `anthropic.Provider`（`NewProvider(options, quote, http, clock)`；`quote` 為 nil 時用 `pricing.DirectGlobal`） |
| `pricing.rs` `DirectGlobal`（`reserve`／`settle`） | `pricing.DirectGlobal`（`Now` 可注入，預設牆鐘） |
| `quote.rs` `RequestEnvelope::with_previous_response`／`previous_response`／`messages` | `core.RequestEnvelope.WithPreviousResponse`／`PreviousResponse`／`Messages`（`Messages` 每次由 wire 解出新副本，維持 wire-only 不可變） |
| `provider.rs` `for_id`／`is_known`／`codec_for`／`ProviderInitError` | `runner.ForID`／`IsKnown`／`CodecFor`／`ProviderInitError`（`Reason` 為穩定代碼） |

- `Send` 經 `Client.CompleteEncoded` 送 `core.RequestEnvelope` 的 wire；不是 Claude 的請求回 `CodeInvalidRequest`，不碰網路。
- 與 Rust 的差異：endpoint 只收官方 HTTPS（Rust 的 loopback 測試分支不移植，`TestOnlyTheOfficialEndpointIsAcceptedByTheProvider` 取代 `test_build_refuses_all_non_loopback_endpoints`）；`settle` 與 Rust 一致，數字欄位必須是 `json.Number`（走 `serdejson.DecodeAny` 解出的回應）。
- golden 請求位元組、hash、預留與結算（`provider_seam_test.go`）與 Rust 逐位元組相同；`anthropic` 套件已登錄 redactguard（`redaction_guard_test.go`）；`Client`、`MessagesRequest`、`ModelsClient`、`OneShotRequest`、`StreamAssembler`、`StreamError`、`Provider` 都有值接收者的 `String`／`GoString`／`LogValue`，只印長度與標籤，不印金鑰、prompt 或上游訊息。`pricing/testdata/real_*.json` 為 Rust `tests/fixtures/api_bot` 的副本。

### P3-4f 第三段：啟動恢復（#2482）

- `Recovery`（`startup_recovery.go`）＝`startup_recovery`＋`startup_abandonment`＋`restore_startup_cursor_body`：`RecoverPage` 逐筆取 `StartupGuard`（Busy 計為 unresolved、NotStartup／Storage 中止），Applied 歷史先過 `classify`（`startup_history.go`，只讀；run 還活著只收被取代的舊 receipt，stopping／starting 連 owner 一起收，已終止的 run 不合法即 unresolved），再看 checkpoint（Safe／Fenced／Unresolved），Pending 走 `ConsumeReceipt`，Ambiguous 以 probe 確認。
- `RestoreCursor` 在寫入交易內重驗 checkpoint、receipt、owner 與訊息，做完一律 rollback，只在游標 CAS 成功時安裝；rollback 失敗時撤回剛安裝的游標。
- `RecoverAll`＝逐頁恢復（不安裝游標、任何 unresolved／fenced 即失敗）後 `AbandonAll`：每個 run 取 guard，單一交易內驗證可放棄（無其他活 run、無 pending receipt、無已有回覆的在途 turn）、收尾 reserved attempt 與 turn、把 run 設 exited／`api_restart_abandoned`；有任何殘留回 `api_startup_unresolved`。
- `RecoverySteps` 把上述接成 `StartupGate.Barrier` 的 `StartupSteps`；`Prune` 先看是否被未 applied 的過期 receipt 擋住（`api_startup_retention_unresolved`）。
- `HasAPIBots`（`retention_scan.go`）是 barrier 與線上掃描共用的「有沒有 API bot」查詢（含已軟刪除），SQL 與 `startup_gate.rs`／`retention.rs` 逐字相同。`RetentionScanOnce` 對應 `retention::scan_once`：gate 未開或關機中不掃；每頁 64 筆；沒有 owner run 的候選只記延後原因；其餘依序取 bot lifecycle lock → `RetentionGuard` → 寫入交易內 `RetentionProve`＋`RetentionDeleteOn`，任一步不成立就延後、不刪。排程（誰定期呼叫）尚未接線。
- `retention_tests.rs` 的轉譯在 `retention_test.go`（#2533，19 條；10 條等 #2523 的路由／intent／ticker 接線）。與 Rust 已知差異（寫入層共用，非掃描本身）：shadow 寫入交易有 2 秒預算，證明超時時 `RetentionProve` 回 `api_retention_storage`、本輪延後不刪（Rust 無預算；`-race` 下 4096 筆收據會撞到，測試帶 30 秒預算）。交易內回錯時 `WithWriteTx` 會回滾，回滾失敗回 `db.ErrWriteTxRollback`（不再 `errors.Is` 交易內的錯誤，呼叫端把自己的哨兵當正常延後時也擋不掉），對應 Rust `tx.rollback().await?`（retention.rs:86、91）。延後原因的 log 在回滾前寫（Rust 在回滾後），不影響資料。
- 生命週期 owner（`detached`）panic 時回 `unconfirmed` 並保留隔離標記，不讓整個行程崩潰（對應 Rust tokio task panic）；`own()` 在寫 finalized proof 前有 race point `api_same_run_proof_before_cas`。
- API prompt 路徑（#2547）：`runtime.Prompter.Prompt` 對應 `native_prompt.rs`（SQL 逐字，守門 `TestNativePromptAndFreshTargetSQLMatchTheRustSourcesVerbatim`）。`runtime.NewPrompter(native, PromptDeps)` 建立，五個依賴缺一就回 `ErrPrompterNotReady`（不放進 `NativeDeps`：cmd 的 apibot 接線不准有 nil 欄位，prompt 路由接線時才建）：`Maintenance`（維護窗口）、`Attachments`（`Resolve` 回完整附件，交易內 `BindTx` 收 Resolve 過的附件）、`Compose`（reply quote 組字）、`Spawner`（`NativeSpawner`，正式為 W4 的 `(*runtime.Production).SpawnNative`）、`Publish`。同一 client_request_id 重送時，`attachments_json` 照 Rust `Vec<Attachment>` 完整解碼（缺 id／name／mime／size／path 任一欄就視為空清單），與這次的附件 id 不同即 unconfirmed。`nativeprompt.PromptAPI` 把它轉成 `prompt.APIBot`。`runtime.Native.FreshTarget` 對應 `api_fresh_target`（bot gate 最多等 3 秒）。
- `identityForTurn`：`ExistingSessionOwner` 回 `(_, true, err)`（session 存在但 owner run 查詢失敗）是 unconfirmed，`(_, false, err)` 是 upstream。
- `stop.Deps.Race`（選填）是 stop 服務 race point 的對外入口；`SettleHooks.AfterCommitPrePublish` 是 completion commit 與 cursor publish 之間的掛點。
- 未移植：`startup_gate_tests` 中依賴 `App` 整機的測試（1 MiB 堆疊、fake dependencies、port 預設值），留給 spawn／wiring 段。

### P3-4f：explicit retire 與 retention 證明（#2482）

- `Native.ExplicitRetire`／`retireLocked` 對 `explicit_retirement.rs`；`RetentionProve` 對 `retention.rs::prove_body`（每頁 `LIMIT 64`、`turn_id` 游標、第 4097 筆回 `api_retention_evidence_bound`）。scan_once 在 `retention_scan.go`（#2516）。
- 寫入交易開不起來（排不到寫入通道、`BeginTx` 失敗或逾時，交易函式沒有執行）：`CoreStore.Write`／`db.WithWriteTx` 回的錯誤包 `db.ErrWriteTxBegin`，與交易內失敗、commit 失敗分開。retire 遇到它就解除 quarantine 並回 `RetireStorage`（對 Rust `begin_write` 失敗時先 `clear_explicit_retire` 再回 `E::Storage`）；commit 失敗才走 readback（session 還在就保留 quarantine 回 unconfirmed）。
- 逾時：Rust 的寫入交易沒有時間上限，Go 有 2 秒預算（`db.WithWriteTxBudget` 可調）。4096 筆收據的整個 retire 在非 race 建置約 0.14 秒；預算在證明途中用完回 `RetireStorage`、解除 quarantine、session 保留。

### P3-4f 第四段：spawn 主體（#2482）

- `Runtime.Spawn`／`SpawnNative`（`spawn.go`）＝`spawn_with_dependencies_body`：同取 bot＋run 兩把 gate（順序固定、ctx 併入 shutdown）→ quarantine 檢查 → 清終態 control → `PriorFor`＋`VerifyProof`＋游標比對 → `Plan` → 同對話檢查 → `identityForTurn`（既有游標沿用並於跨 run 時 generation+1；沒有游標但有舊 session 時取舊 run 的 admission gate、確認無活躍 owner、`ProveNativeResume` 後安裝游標）→ `runner.New`／`Rebind` → 模型切換 note、`needsUpdate` 指令更新區塊、附件內容 → `Save` → `Install`。
- 回合任務（`turnTask`）：native 時等 release（shutdown／取消／拒絕皆回 Cancelled）；`RunWithWrapUp` 配軟（85%）硬（+120 秒）期限；之後依序記 compaction／模型切換 note、`stop_reason`、time-limit／cap、`MapRunnerResult`、user_interrupted 改寫、失敗原因，Completed 時把最後有文字的回應送進 `FinalText`（任務結束一律關閉通道，owner 不會卡住）。
- native：`Install` 後才呼叫 `AdmitNativeDelivery`；失敗或 shutdown 時 `accept=false`、取消、釋放兩把 gate、等 join 後回 Unconfirmed；成功才 `accept=true` 並放行 runner。
- 與 DB／設定／agent_md／同 run 驗證／native_resume／附件讀取有關的部分以 `SpawnPorts` 與 `TurnPlan` 注入，由接線段實作；`Plan` 一次回傳 bot／project／run 驗證後的 prompt、系統提示、限制、工具與 provider 工廠。
- shortcut：`Plan` 把 `validated_turn` 與 limits／deps 的錯誤合併在同一次回傳，與 Rust 的先同對話檢查再算 limits 的錯誤順序略有不同（兩者都不產生副作用）。

## P3 主 prompt、slash、冷恢復選單與續行提示（P3-2l，#2487，`internal/lifecycle/prompt`）

- 冷恢復選單（`claude_resume_menu.rs` → `ResumeMenu`）：`AcceptIfShown`／`AcceptOn` 只在游標停在 Resume、兩次讀到的畫面（pane、來源、截斷、文字）完全相同、run／host 世代／pane session 每次按鍵前重查都仍有效時，經 `Hosts.RunIfCurrent` 按一次 Enter；任何一道不過回 `ErrColdResumePending`（`cold_resume_pending`），不重貼訊息。WARN 表（每組 run＋原因一次、上限 256、24 小時過期）、60 秒告警計時（觀測中斷 30 秒重算）與 `ops_alert` 入列（`supervisorinbox.PushInbox`，巡檢 bot 帶 `to_role=responder`）照 Rust。`AfterStart` 等空框連續 4 次穩定。介面：`Client`（pane 讀寫、`AgentGet`）、`Hosts`（`IsCurrent`、`RunIfCurrent`）、`Runs`（`ClientForRun`、`PaneTargetStale`），全部 nil 時 `NewResumeMenu` 拒絕。
- 與 Rust 的差異：Rust 的 WARN 表與 pending 表是行程全域單例，Go 收在 `ResumeMenu` 實例裡（組裝端只建一個）；Rust `Mutex` poison 的情境 Go 不存在；淘汰同時間的項目時 Go 依鍵排序取最小（Rust HashMap 順序不定）。
- 續行提示（`resume_nudge.rs` → `Nudger`）：`BusyBeforeRestart`／`PriorRunEndedBusy`／`Arm`／`Poke`／`CheckAt`／`WithdrawUnlessResumed` 照 Rust；候選表同樣只在記憶體。transcript 只讀本機（`transcriptread.ReadTail`，512 KiB），JSONL 每行用 `serdejson.DecodeAny` 嚴格解碼（尾端垃圾視同壞行略過）。排隊、flush 排程、身份設定目錄、撤回 queued turn 走消費端介面（`NudgeServices`、`Revoker`）；`Manual` 只給測試，關掉自動排程。
- slash（`slash.rs` → `Slash` 與純函式 `SlashGate`／`LiveGate`／`LiveSlashCommand`／`ComposerSettled`／`LiveApplyWindows`）：打字前一律先 `MarkPaneTyped`（`runs.pane_typed` 寫不進去就一個字都不打，回 `pane_typed_not_persisted`）；`SendTextRecorded` 打完才把補充記成進行中回合的 `supplement` 使用者訊息並推 `message_added`。`sendSlashLine` 遇 claude 換模型確認框時先重讀確認仍在才按 `1`，按完讀不到就回錯、不補 Esc；確認框關不掉才 Esc。`waitComposerSettled` 6 秒、每 500 ms 一讀，兩次相同的空框才算穩；任何一次讀失敗都不寫 runtime。agy 改模型先過 `AgyModelAllowed` 與帳號清單（`AgyServices.ModelUnlisted`），送後以 footer 回讀；grok 以畫面框底回讀模型與強度；codex 走 `live.Applier`（回合中只允許 fast；`ApplyLiveSettingInterrupting` 在 delivery＝ok、無欠打斷、維護窗口未持有時才 Esc 打斷再送 `continue`）。`/compact`：API kind 只在 idle 且無在飛回合時走 `APINativePrompt`；agy 先拒擋框、忙碌與非空框；codex 送出後補一筆 `external`／`in_flight` 回合並啟動 progress。
- 與 Rust 的差異：Rust 的 live-apply 視窗與 pane_typed 記憶是行程全域，Go 收在注入的 `LiveApplyWindows`／`PaneTypedMemo`；Rust 的 `race_point` 改為 `Slash` 的測試鉤子（afterEnter、beforeConfirm、afterAnswer、beforeSettle）。runtime 欠帳（`live_apply_debt`）、執行目標、codex 套用、打斷收尾、bot_status 推送與 progress poller 都經介面注入（`LiveDebt`、`ExecTargets`、`CodexLive`、`Interruption`、`BotStatusEmitter`、`ProgressArm`），任一為 nil 時 `NewSlash` 拒絕。`ApplyGrokStartupEffort` 照 Rust 是空操作。
- 主 prompt 的資料面（`prompt.rs` → `Prompts`）：`MarkDelivery` 在同一交易裡先搶第一次送達（`delivered_at`＋`restamp_pending=1`）再寫送達欄位；排隊超過 5 秒的回合把使用者訊息移到送出時間並重推同 id 的 `message_added`，失敗時欠帳留在 `restamp_pending`，經 `BgTasks` 退避重試（2／5／15／30／60 秒），開機由 `RearmQueuedPromptRestamps` 補（API kind 與查不到 bot 的回合不動）。`RetractUnsentTurn` 在一個交易裡解綁附件、刪訊息、只在 turn 仍 `in_flight` 時刪 turn；撤不回來改經 `OwedDelivery.Closed` 收成 failed，再寫不進去就是欠著（`Unretracted.Owed`，回 uncommitted）。`AnswerForTurn`、`QueueForNextTurn`（唯一約束衝突才回 409，其他寫入失敗回 502）、`CheckSameText`、`NotAttemptedError`、`MaintenanceRefusal`（讀不到窗口也擋，`nil` port 視同讀不到）照 Rust。
- 送字前的畫面閘門（`prompt.rs` → `Guards`）：`PaneReadyForPrompt` 讀 pane 失敗一律 409 可重試；claude 依序處理冷恢復選單（交給 `ResumeAcceptor`）、未登入（`needs_login`＋系統提示）、Dangerous rm（不按鍵、通知只寫一次）、Auto mode（重讀確認仍在才選 keep bypass，按完仍在回 `dialog_open`）、Switch model（重讀後 Esc）、編號選單；agy 的擋路框與工具確認；grok 信任框先讀主機與目錄（讀不到就不寫信任、不按 y），寫完信任再重讀確認才按 y；codex 的 cwd 提示、hook 審核、模型升級、額度切換建議、更新選單一律不替使用者選，`/model` 選單關不掉回 `picker_open`。`FinalAgentPromptGuard` 是 agent.prompt 前最後一道：host 世代、run／pane／session 未變、agent session 存在且同一個、pane 讀得到且沒有擋路框，codex 續跑的 run 另要求輸入框可送。
- 與 Rust 的差異：Rust 掃不出非 UTF-8 的專案路徑會在解碼時報錯，Go 掃進 string 不會失敗，改為明確檢查 UTF-8，讀不到一樣不按 y。
- 主 prompt 編排（`prompt_inner` → `Orchestrator`）：api kind 直接走原生路徑（不支援的參數一律 400）；CLI kind 在 bot 鎖內依序做分享 token、移交拒收、閒置喚醒、打斷與欠帳收尾，再過四段閘門（前置：冪等與 agy 已插入、維護窗口；run：冷恢復選單、`superseded_run`、忙碌排隊；送出：插隊資格、恢復驗證、打斷寬限；送出前：畫面閘門、unknown 回合、草稿、steer、送達計畫）。建 turn 的那一句帶 run 未變與派工依據條件，寫不進去回 `run_ended`／`relay_dispatch_changed`；commit 後維護窗口再查一次，開了就撤回。送字、插隊、steer、送達計畫、附件、帳本、busy_send 都是小介面，由 delivery（P3-2k）與後續單接上。`QueueNudge` 寫 daemon_notice 佇列，可直接當 `NudgeServices.QueueNudge`。
- busy_send（`BusySender`）：使用者、relay、daemon 通知各一個 `awaits_idle` 槽；讀槽到寫入在同一個寫入交易裡，搶輸或撞唯一索引一律回 409 `queue_slot_taken`，`holder` 說是誰佔的（user／start／daemon／agm／bot，自稱的 relay 不帶名字）。附件綁定在同一交易（`AttachTx`），AGM 歸屬經 `AgmOwnership`。實作可直接當 `OrchestratorDeps.Busy`。
- steer（`codex_steer.rs` → `Steerer`）：插隊不建新回合，那一句記成進行中回合的補充（`sent_via=supplement`），回 `send_now: "steered"`。打字前先在 `codex_steers` 記 `pending`，同一個 request id 重送以記憶體快取（上限 1024、滿了淘汰一筆）或 DB 帳為準、不再打第二次；字不同回 409；一個字都沒進 pane 就撤掉 pending 帳。claude 2.1.281 起走 `ClaudeSteerDelivery`（`queue.SendNow.SteerDelivery`），其餘走一般送出。補記訊息或綁附件失敗回 503（`sent:true`），重送只補記。實作可直接當 `OrchestratorDeps.Steer`。
- 插隊送出（claude send-now）：`OrchestratorDeps.SendNow` 直接用 `queue.SendNow`、`Interrupt` 用 `stop.Service`（編譯期斷言）；打字、按鍵、送達證據由 delivery 的 `SendNowServices` 提供。欠著收尾的 owed_delivery 仍未移植：run 結束、停 bot、Esc 與 hook 補帳那幾條路徑隨 P3-2o 接線。
- 接線待辦：`queue.Gates.AcceptResumeMenu`／`WithdrawUnlessResumed` 與 `delivery.ClaudeResumeMenu` 改接本套件；`NudgeServices.QueueNudge` 接本單第三段的 `QueueForNextTurn`（`daemon` lane）；`poller.ExternalTurns` 以 `LiveApplyWindows.Match` 壓掉 live apply 自己造成的外部回合（三條 daemon 測試還沒轉譯）。

## P3 lifecycle shadow 回放（P3-2r，#2504）

- 樣本：`scripts/ops/shadow-record-lifecycle.py`（已隨 Rust 退場刪除，樣本輸出保留）原本在沙盒裡跑 release 版 Rust daemon（`[golden] trace=true`）、真 herdr 與 stub agent，錄下 claude／codex／agy／grok 共 36 個 `POST /hook/{provider}`，另用 `herdr pane report-agent` 回報 pane 狀態，覆蓋 herdr 開 external 回合、Stop 從 transcript 補回 user prompt 的路徑；沙盒 HOME 的 transcript roots（claude projects、codex sessions、agy brain）照 CLI 順序逐步寫入，Rust 才會收 `transcript_path` 並讀檔。輸出存成純文字 `godaemon/internal/lifecycle/hookproc/testdata/shadow/hooks/{trace.jsonl,init.sql,expected.sql,transcripts.jsonl}`；`transcripts.jsonl` 每行是 `{before_hook, path, line}`，回放在第 n 個 hook 前把 `before_hook == n` 的行附加到暫存根下的 `path`，路徑換成 `/shadow-rec`，hook token 換成常數；repo 不放 sqlite 檔。
- 回放：`TestShadowReplayOfRecordedHooks` 以 `testdb.Fresh`＋`*.sql` 組 bundle，交給 `shadow.Run`。driver 收到 `herdr_event` 時，用替身更新 `runs.agent_status`，並在轉 working 時以 `turnclose.InsertExternalTurn` 開回合（Go 的 StatusStore 與 `ExternalTurns.Begin` 未接）。hook 照 Rust `runners/hookrecv.rs::receive` 分流：StatusLine 拿 bot 鎖跑 `ProcessLocked`，其餘走 `hookinbox.Accept`→`ProcessFor`→`MarkDone`。transcript 判斷接真 `transcriptread.AllowedFor`／`LocalAllowedFor`（roots 對齊 Rust `trusted_roots_for`），中斷收尾接真 `stop.Service`，WS 走 `messages.WireMessage`／`WireTurn`，`db.SetNowFunc` 接回放時鐘。
- 判定：殘留差異必須與 `attributedHookDiffs` 逐項相同（目前 `bot_status` ×46、`turn_progress` ×5、`quota_cache` ×1，皆為缺接線）；扣除後的 diff_rate 必須 ≤ Gate 1（5%）。原始 diff_rate 26.53%；臨時整合 W0–W1E／W8 的真接線量測與缺口清單也在收斂路徑見 `reports/go-p3-2r-checkpoint.md`。
- HTTP 回放：新產生的 ULID 依 Rust／Go 回應 body 的同一位置配對（`shadow.IDMap`，只在狀態碼相同且有錄到 body 時學），後續請求的路徑與 body 先換成 Go 的 id 再送，比對前再換回來。`shadow-replay` 只接 `P2HTTPDriver`：supervisor、回合與排程沒有 driver，回放那些錄製得到的差異是「沒有跑」，不是 Go 的錯。
- 引擎選項（`internal/shadow/ulidrefs.go`）：
  - `RemapULIDRefs` 依內容配對新 ULID，並改寫跨表與 WS payload 內的參照。
    - 配對簽章裡，JSON 欄位先正規化鍵序；尚未配對的新 ULID 視為萬用值，讓 turns↔hook_events 這種互相參照也配得上。
    - 內容配不上的剩餘列，只有兩邊各剩一筆時才配對。其餘保持 missing／extra，不按位置硬配。
  - `TimestampSlackMS` 只對 `WriteTimestampWhitelist` 列出的完整路徑放寬，用來吸收 Rust inbox 非同步處理造成的時間差。
    - DB 寫成 `表.欄`；`_json` 欄位內寫 `表.欄.鍵路徑`，例 `runs.status_json.agm_state_at`。
    - WS 寫 `ws.<kind>.<payload 路徑>`，例 `ws.bot_status.run.subagent_json.at`。
    - 不在清單上的時間欄位，差距在容許值內仍算差異。
    - 推導時間用 `DerivedTimestamps`：只有在兩邊相對同層 `From` 欄位的位移相同、且位移在 `Offsets` 內時才放寬。preset 用它處理 `limit_hit.until`：只在保底分支（`at`＋5 小時或 7 天）放寬；有讀數時 `until` 是上游的 `resets_at`，差距仍算差異。
  - 背景 WS 事件兩邊都濾掉。lifecycle／hook 回放一律用 `shadow.WithLifecyclePreset(RunOptions{…})` 套同一組比對選項（ULID 改寫、500ms 容許、開機背景表與事件、hook 寫入時間白名單），contract 情境 harness 與 hookproc 回放不各自列。
- driver 依賴 hookproc 測試裡的 fake Host，所以留在測試內；等組裝根完成後再搬進 `internal/shadow`，並接上 `cmd/shadow-replay`。

## 分享 bot 的遠端檔案、位置、籠子與管理（P3-5d，`internal/share/admin`）

對照 `crates/am-share/src/share/{remote_fs,site,cage,admin}.rs` 與 `share/mod.rs` 的保留標記鎖。測試對照：`reports/go-p3-5d-test-mapping.tsv`。

### 段一：remote_fs（遠端檔案原語）

- 腳本模板（`templates.go`）是 Rust 原始碼裡 `r#"…"#` 字面的逐字複本，`rustFormat` 照 `format!` 的具名參數展開（`{{`／`}}`、`{name}`，缺參數 panic）。`TestScriptTemplatesAreTheRustLiteralsVerbatim` 每次以字面路徑讀 `remote_fs.rs`、`am-base/src/outbox_remote.rs` 比對模板與佔位名稱；Rust 多一段腳本時 `TestRustRawLiteralCountsAreCovered` 會紅。兩檔已在 `scripts/ci-rules.tsv` 列為 `daemon,go`。
- `am-base::outbox_remote` 的 `directory_identity_helpers`、`file_identity_helpers`、`remote_dir`、`hex_bytes` 在 Go 尚無共用版，本單以私有複本接上（`helpers.go`、`templates.go`），移植 outbox_remote 時改用共用版。`outbox` 套件新增 `WithheldName`（先轉 ASCII 小寫，對齊 Rust 呼叫端的 `to_ascii_lowercase`）、`ContentIsWithheld` 兩個匯出。
- `ParseRFSFrames` 與各 `Parse*` 照 Rust：沒有標頭、長度不符、框後缺換行、DONE 之後還有東西一律 `ErrUnavailable`；未宣告的標籤 `ErrUntrusted`；有 `ERR` 框就依內容分 `NOTFOUND`／`EXISTS`／`FULL`／`TOOLARGE`，其餘 `ErrUntrusted`。走 Rust `ssh_exec_timeout`（回 `String`）的操作，Go 先以 `utf8lossy` 轉換再解析；走 `exec_bytes`／串流的保留原始位元組。
- 連線：`FencedConn` 的每次 I/O 都在 `Authority.RunIfCurrent` 之內送出（對應 `HostFence::run_current`），不是當前權威就回錯，呼叫端一律當 `Unavailable`。依賴（`Authority`、`Transport`、`ConnInfo`）任一為 nil：`IsConnected` 回 false、I/O 回錯（fail closed）。`Transport` 的正式實作是 `SSHTransport`（段四）；測試替身真跑本機 `/bin/sh`（`HOME`／`TMPDIR` 指到暫存目錄）。
- 名額：每台主機 4 格（`HostShareSlots`），下載串流最多 3 格（留 1 格給其他分享動作），`OutboxStream` 用 TryAcquire 回 `ErrFileBusy`；`Permit.Release` 可重複呼叫。
- `OutboxStream` 回傳的 `Body` 每次 `Read` 都經 `Conn.Auth.RunIfCurrent`（同 Rust `body_stream`／`collect` 的 `fence.run_current`）；主機換代後再讀回 `ErrSuperseded`，失敗後一直失敗。
- preflight：`claude --version` 走 `ExecPathTimeout`（帶 `RemotePathPrefix`），多行、空、`NOCLAUDE`、非版本各有原因字串；managed settings 只認第一行 `AM_MS=` 的 `NONE`／`FOUND`，其他（含 ssh 失敗）都拒絕。

已知差異：
- mtime／ctime 奈秒以 `int64` 存（Rust `i128`），西元 2262 年後溢位，屬現實不會出現的邊角。
- `hexBytes` 不接受 `+f` 這種帶正號的十六進位位元組（Rust `u8::from_str_radix` 接受）；輸入來自遠端 `od`，不會出現。
- `RemoteFile` 以 `Close()` 釋放名額與串流（Rust 靠 drop）；呼叫端必須 Close。

redactguard：含檔案內容或檔名的型別（`RFSFrame`、`PrivateFile`、`ReadWithStat`、`PhotoResult`、`RemoteFile`）只印長度；其餘只帶路徑與數字，登記為 exempt。

### 段二：site、cage、admin

- `site.go`：`Resolve`／`ResolveIncludingDeleted` 照 Rust 回 `Local`／`Remote`／`ErrNotShareBot`／`ErrSiteUnavailable`；查詢失敗一律當 `Unavailable`（不當「不是分享 bot」）。`Store.ShareSiteRow` 用的兩段 SQL 與 `mod.rs` 的 `share_outboxes`、專案查詢、`admin.rs` 的 `UPDATE bots SET cwd` 都在 `sql.go`，由 `TestShareSQLMatchesRustVerbatim` 以字面路徑逐字比對 `site.rs`／`mod.rs`／`admin.rs`；`site.rs`、`mod.rs`、`admin.rs`、`cage.rs`、`folder.rs` 已在 `scripts/ci-rules.tsv` 列為 `daemon,go`。
- `cage.go`：`CheckProfile`／`CheckCreate`／`PreflightConflict` 的 reason 與訊息逐字對齊；`CageEnv`、`CageSettings`、`LaunchArgs`、`SystemPrompt`、`LatestOpusIn`、`RemoteCagePath` 是純函式。`IdentityEnv` 在 bot 有 identity 但查詢未接線時回錯，不悄悄不帶 identity 啟動。
- `prepare.go`：`Prepare`／`InstallPrompt`。本機的保留標記（`mark/unmark_share_keep`）與 bot 目錄的系統提示寫入還沒有 Go 版，經 `LocalShare` 介面接入（`CoreLocalShare` 以函式欄位接上；未接的提示安裝回錯、標記只記 warning，與 Rust 失敗時的行為相同）。
- `admin.go`：`ReserveShareBotOn`／`FinishShareBotOn`／`ShareableBot`／`State`／`BaseURL`。遠端資料夾的 unsafe 檢查改用 `core.UnsafeRemoteFolderReason`：**一律不分大小寫**比對（Rust 以 Path 逐位元比對），因為遠端可能是 macOS 的 APFS，`~/.SSH` 就是 `~/.ssh`；比 Rust 嚴，只會多拒絕。遠端回滾只送 `rmdir`（`RemoveCreatedFolder`），從不呼叫本機 `RemoveAll`。依賴任一為 nil 都回 `LcUpstream`。
- `core` 套件新增 `FolderBad`、`UnsafeRemoteFolderReason` 兩個匯出（`export_admin.go`）。

### 段三：keep_sync_lock（保留標記鎖與補做巡邏）

- `keepLock` 對應 Rust `KEEP_LOCKS`：每個 (host, bot) 一把鎖，取鎖時清掉沒人持有、也沒人在等的項目；等待可被 ctx 取消，取消時放掉引用，下一個寫入者不會卡住。
- `setRemoteKeep`、`KeepShareOutboxes`、`DrainKeepPending`、`KeepNewRemoteShare`、`RevokeBotShare`、`RevokeProjectShares` 照 Rust 的順序：先作廢 token、再拿掉標記；主機斷線就記進 `share_keep_pending`；巡邏照 bot 的**現況**決定放或拿（不照當初排入的動作），整段持有該 (host, bot) 的鎖。`Kick`（portal 斷線）是可選的函式欄位，portal 移植前為 nil。
- `GuardsFromBotPrincipal` 回 `(bot id, 是否擋)`：查詢失敗或 store 為 nil 一律擋（fail closed），對應 Rust 的 `Some(id)`／`Some("")`。

段二／三尚未接線：`Transport` 正式實作、本機 `mark/unmark_share_keep`、bot 目錄私有檔寫入、identity env 查詢、claude 模型清單、portal `kick`，都經小介面接入，等對應單移植後接上。
段二／三尚未接線：本機 `mark/unmark_share_keep`、bot 目錄私有檔寫入、identity env 查詢、claude 模型清單、portal `kick`，都經小介面接入，等對應單移植後接上。

### 段四：`Transport` 正式實作（#2531）

對照 Rust `HostConn::{ssh_exec_timeout, ssh_exec_stdin, ssh_stream}`（`crates/am-base/src/hosts.rs`）與 `SshStream`。測試對照：`reports/go-p3-2531-test-mapping.tsv`。

- `admin.SSHTransport{Port: *hostexec.Port}` 實作 `Transport`，接在 P3-0j 的 `hostexec` 上（同一套 SSH argv、`SSHTargetProblem`／`SSHOptsProblem` 驗證與程序群組 kill），不另寫 ssh 層。shadow／Replay 模式不建立它（W0 的 deny port 拒絕 `HostExecPort`）。
- `Exec` 與 `Stream` 都只接遠端主機：`local` fence 在委派前就回 `PortInvalidInput`，不啟動任何行程（Rust `ssh_exec_timeout`／`ssh_exec_stdin` 對 local 同樣 bail）。
- `Exec`：沒有 stdin 資料時 script 經 stdin 送進 `/bin/sh -s`（Rust `ssh_exec_timeout`），有資料時 script 放 argv `/bin/sh -c`、資料走 stdin（`ssh_exec_stdin`）。`timeout` 經 `ports.WithExecBudget` 當這次呼叫的預算，不被 port 的 `DefaultTimeout` 截短；`timeout<=0` 用 30 秒（Rust `SSH_EXEC_TIMEOUT`）。輸出不設上限（Rust 無上限；會有大輸出的呼叫端走 `Stream` 自己限長）。非零退出回 `PortFailed`「`ssh <主機> failed (exit status: N): <stderr|no stderr>`」，ssh 本身失敗（255）回 `PortUnavailable`；呼叫端一律當 `ErrUnavailable`，與 Rust 相同。
- `Stream`（`hostexec.Port.Stream`，回 `*hostexec.Stream`）：script 經遠端看門狗放 argv，stdin 資料寫完後寫端保留到 `Close`／ctx 取消（寫入失敗回錯並收掉行程）；stdout 直接是管線，不落地暫存檔；stderr 另收最多 64 KiB（Rust 管線接上不讀，遠端寫滿會卡住）。
  - 圍欄：送出前檢查 `Generation` 等於目前世代、主機未退役，否則 `PortConflict`／`PortNotFound`，不啟動 ssh。`local` 主機回 `PortInvalidInput`。
  - `Close`：殺掉整個程序群組（直接子行程先退出也照殺，收掉留在群組裡、還握著 stderr 的子孫）、以讀取期限打斷進行中的 `Read`、關管線並回收；stderr 讀端等不到 EOF 時直接關掉，讀 stderr 的 goroutine 一定結束。可重複呼叫。
  - 本機群組所有權：ssh 由一個 `/bin/sh` leader 啟動（leader 是程序群組 leader，ssh 是它的子行程），leader 等 ssh 結束後把退出碼經額外 fd 回報，Go 端用它判斷「已退出」與退出碼；leader 本身直到 `Close` 才 `Wait` 回收，在那之前它至少是殭屍、群組號不會被重用，所以 `Close`／ctx 對群組送訊號一定送到自己的群組；`Close` 在開始 `Wait` 之前先在鎖內標記「不再送訊號」，之後遲到的取消 callback 一律不送；`Wait` 也受同一個期限限制，逾時回「process did not exit after kill」，回收由背景的唯一回收者在行程真正退出時完成。
  - 遠端回收：遠端命令一律包一層看門狗（不論有無 stdin 資料）：看門狗是脫離前景的背景行程，先用 `head -c <長度>` 把 stdin 資料交給 script（資料送完 script 讀到 EOF），之後繼續讀 ssh 的 stdin；本機 stdin 寫端在 `Close`／ctx 取消時才關（資料 EOF 與取消分開），ssh 斷線也一樣讓它讀到 EOF，接著對自己的程序群組（sshd 為這條命令開的 session）送 `TERM`、2 秒後送 `KILL`（看門狗自己忽略 `TERM`）。看門狗活到串流結束，script 的直屬 shell 先退出、後代仍握著輸出也收得到；script 自己結束時包裝層直接帶退出碼離開，不等 stdin。另有一個獨立的連線監看行程：包裝層啟動 script 之前，先從自己往上找最近的 `sshd`（含 `sshd-session`）或 `dropbear` 祖先行程（這條連線的 sshd；Linux 讀 `/proc/<pid>/status`，沒有 `/proc` 才用 `ps`），找到才啟動監看並開始 script，每秒檢查它是否還在，不在就同樣 `TERM`→2 秒→`KILL`；資料管線塞滿（遠端還沒讀 stdin）時 stdin 的 EOF 傳不過來，靠它收。往上找不到（連線在監看就位前就斷了，包裝層已被收養到 init／subreaper）就在 stderr 說明後直接以 1 結束，script 不會開始。`Stream` 一律用專屬 ssh 連線（`-o ControlMaster=no -o ControlPath=none` 排在主機選項之前，使用者 `~/.ssh/config` 的 ControlMaster 蓋不掉）：共用連線時 sshd 不會因單一串流結束而離開，監看就失效。
  - 與 Rust 的差異：遠端 script 提早關掉 stdin 時，剩下的資料由看門狗讀掉，大資料不再因此回「write stdin」錯（Rust 會）；ssh 本身先結束時仍回 write stdin 錯。
  - `Close` 從進入起算只有一個總期限 `ReapTimeout`，等命令退出、等 stderr EOF、等 leader 回收各段共用剩餘時間。stdout EOF 後命令在期限內沒退出就被強殺回 `PortFailed`「still running … after stdout ended, killed」，不當成功（呼叫端主動 `Close`／ctx 取消在 EOF 前殺掉的才不算失敗）。被打斷的 `Read` 回錯，不會看起來像正常結束，之後的 `Read` 回 `hostexec.ErrStreamClosed`。這是 5d 接線條件：`fencedBody.Read` 持有主機 authority gate，`Close` 打斷後 retire（重連／repoint）才拿得到寫鎖。
  - `ctx`：取消或到期同樣殺行程並讓 `Read` 回 `PortUnavailable`（`Cause` 為 `context.Canceled`／`DeadlineExceeded`）。`ctx` 管整條串流的生命週期（Rust 靠 drop），呼叫端要傳涵蓋整段下載的 ctx（請求 ctx），不能傳只涵蓋開啟階段的短 ctx。
  - 結束：stdout 讀到 EOF 回 `io.EOF`（同 Rust `Ok(0)`，長度由呼叫端比對）；遠端的退出碼與 stderr 由 `Close` 回報（Rust 不檢查）：255 回 `PortUnavailable`，其他非零回 `PortFailed`；由 `Close`／ctx 主動殺掉的不算失敗。
- 已知差異：Rust `ssh_exec` 忽略 script 寫入失敗，Go 在退出碼 0 但 stdin 沒寫完時回錯（`hostexec` 既有行為）；`sh -s` 正常會讀完 script，實際不會出現。
## 欠著的送達結果（owed_delivery，#2487，`internal/lifecycle/owed`）

- `owed.Service`＝`owed_delivery.rs`：送達結果（`Delivered`／`DeliveredAt`）、收成 failed＋說明（`Closed`）、放回佇列（`PutBack`／`ReleaseClaim`）寫不進 DB 時記成欠著、排定時重試（1…120 秒共八次，取 bot 鎖），回錯讓呼叫端回 503 `delivery_state_uncommitted`；`SettleLocked` 只補寫記下的那一筆、從不重送。
- 同一筆任何一次寫成就清掉舊帳；`delivered_at` 取帳上與這一次較早的那一刻。`Closed` 遇上別的路先收掉時不補說明、送達只在 `pending` 時改寫；放回佇列撞唯一名額（2067／1555）改收成 failed＋`SlotTakenNote`。`unknown` 寫成後呼叫 `LateProof.ArmAfterOwedWrite`。
- 與 Rust 的差異：帳收在 `Service` 實例裡（Rust 是行程全域）；空 turn id 回 `ErrEmptyTurn`、不記帳；定時重試走 `Tasks`＋`Clock`（測試以假時鐘推進，Rust 測試建置直接略過）。
- 介面：直接實作 `prompt.OwedDelivery`、`queue.Owed`（編譯期斷言），另有 `SettleOwedDeliveries`（hookproc）與 `RecordDelivery`（stop 的插隊送出補帳）。`Uncommitted`／`UncommittedAnswer`／`AsUnknown` 對應 Rust 同名函式。
- 接線待辦：組裝端以同一個實例接 prompt、queue、hookproc 與 stop；`RetainBots` 接 bot 刪除。延後的 send-now 測試（run 結束、停 bot、Esc、hook 補帳）等 stop／hookrecv 串接。


## P3 supervisor controller（P3-3f，#2491，`internal/supervisor/controller`）

- `Controller`（`deps.go`）＝Rust `supervisor/controller.rs` 的各段：`Dispatch`（角色、撞限、維護窗口三道閘；409 退避與「輪數上限 20／30 分鐘」兩條保險絲；`LcError` 種類對應與 Rust match 相同）、`BlockStaleQueues`（撤回排隊 turn＋blocked＋`assignment_undeliverable` 同一交易）、`DrainQueue`、`ResumeQuotaBlocked`／`BackfillQuotaLimits`／`parkQuota`、`OnTurnDone`／`LateReplyForTurn`／`Reconcile`（結算、遲到回覆、補事件）、`Notify`／`RecoverUnacked`（巡檢摘要、`delivery_state_uncommitted` 綁 turn、放棄後喚醒另一角色）、`ApplyQuotaPolicy`。
- 外部依賴走小介面，`New` 缺任何一個回 `ErrMissingDeps`（列出缺項）：`Turns`（prompt、撤回排隊 turn、`BlockingQuotaHit`）、`Quota`（撞限讀數、身份、回填、模型）、`Judge`（`ShadowSettled`、`StuckSweep`）、`Maintenance`（`WindowHeld`，讀不到即 fail closed）、`RoleFaults`、`CandidateSwitch`（Rust `runtime::switch_candidate`）、`Config`（`[supervisor]` 的 notify 與佇列等待設定）、`Emit`、`OpLock`（Rust 全域 `supervisor::lock`）。
- `Runtime`（`runtime.go`）＝Rust `runners/supervisor/runtime.rs`：`Spawn` 以 generation 閂保證同一 generation 只有一個迴圈（結束時 CAS 放閂），迴圈內 panic 以 1／2／5／15／30 秒退避重啟、generation 不變；`current()` 讀不到每 2 秒重試、讀到較新 generation 即退休；訂閱 `TurnFeed`，`Lagged` 時 `Reconcile`；`TickOnce` 的段序與 Rust 相同，每段先看 ctx（取消後不再進下一段）、以 `policy.Recorder` 記 `tick:<段>`／`tick:_total`，並以原子旗標拒絕重入；拍點照 tokio `interval`＋`MissedTickBehavior::Delay`：迴圈起來第一拍立即觸發，準時的拍沿原格點，遲到超過 5ms 的拍之後從當下重算一個週期（`tickSchedule`，每拍結束後 `Timer.Reset`，不用會補拍的 `Ticker`）；`Respawn` 讀不到 supervisor 列時 2／5／15／60 秒重試；`BackfillQuotaLimitsOnce` 每台主機一次、失敗 30 秒後重跑。所有背景 goroutine 由 `Wait` join。roles 分類／合併、failover、responder notify／watchdog、watchdog、idle_sleep、primary_keep_warm 經 `Segments` 介面注入。
- SQL 逐字守門：`TestControllerSQLMatchesTheRustControllerVerbatim` 讀 `crates/am-supervisor/src/supervisor/controller.rs`（`scripts/ci-rules.tsv` 該列含 `go`）；store 端的派送／通知 SQL 用 3a 合入的 `assignment_writes.go`／`inbox_queue.go`（逐字守門在該兩檔的測試）。
- 測試對照：`reports/go-p3-3f-test-mapping.tsv`。Rust 以 `ALTER TABLE` 改名或 `make_table_unreadable`／`race_point` 製造讀取失敗的幾條，在 shadow DB（authorizer 禁 DDL）改以整數欄塞文字、假介面回錯或 seed trigger＋故障表切換注入；做不到的列為 not_ported／partial。
- 派送／notify 的上游錯誤寫進 DB `error` 欄時照 Rust `format!("{e:?}")`：`lcDebug`（`rustdebug.go`）輸出 `Upstream("…")`、`Unavailable(Object {"k": String("v")})` 等 `LcError`＋`serde_json::Value` 的 Debug 格式（鍵排序同 BTreeMap）；非 `LcError` 一律當 `Upstream`。限制：Go 解出的 JSON 數字是 float64，整數值的浮點（Rust 端 `1.0`）會印成 `Number(1)`。
- 與 Rust 的差異：generation 閂屬於 `Runtime` 實例（Rust 是行程全域 static），組裝層只建一個；Rust 測試專用的 panic／計數 static 不移植，改由 `Segments` 假件 panic 與 `TurnFeed` 訂閱次數驗證。
- 接線注意（尚未接）：`RoleFaults` 正式實作（Rust `role_faults` 表）、`Maintenance.WindowHeld`（3d）、`CandidateSwitch`（`switch_candidate` 含 config 投影）、`Config` 讀 `[supervisor]`、`Turns`／`Quota` 的 lifecycle／quota 轉接、`Segments` 對 health／failover／responder／idle_sleep／keepwarm 的轉接、`TurnFeed` 對 eventbus 的轉接，以及 daemon 啟動時呼叫 `Respawn` 與各主機 `BackfillQuotaLimitsOnce`。
- `rolefaults.Table`（`internal/supervisor/rolefaults`）＝Rust `supervisor/role_faults.rs`：記憶體內的角色故障帳（重啟重算，不進 DB），實作 controller 的 `RoleFaults`（`Snapshot` 回深拷貝、`NoteNotifyRound` 只收巡檢／協調者）；`Refresh` 每拍看兩顆角色 bot：沒建立就刪掉紀錄，讀不到建立狀態當成已建立；登入失效要「回覆槽是 not logged in」＋「自己那份額度讀數空或陳舊」兩個訊號都成立，畫面讀不到時 `probe_failed` 並沿用上一拍的 needs_login；判定沿用 `policy.Advance`。`Reason` 接 `health.ReadRoleState`，`View` 接 `health.ObserveSources.RoleFault`。依賴 `ports.RunPaneReader` 與 `QuotaView`（`QuotaBaseForHost`、`QuotaStale`、`QuotaReading`），`New` 缺依賴即 fail-closed。
- 接線注意（尚未接）：health 30 秒 tick 在 incidents sweep 前呼叫 `rolefaults.Table.Refresh`、`QuotaView.QuotaStale` 對 quota 陳舊表的轉接、`Maintenance.WindowHeld`（3d）、`CandidateSwitch`（`switch_candidate` 含 config 投影）、`Config` 讀 `[supervisor]`、`Turns`／`Quota` 的 lifecycle／quota 轉接、`Segments` 對 health／failover／responder／idle_sleep／keepwarm 的轉接、`TurnFeed` 對 eventbus 的轉接，以及 daemon 啟動時呼叫 `Respawn` 與各主機 `BackfillQuotaLimitsOnce`。

### 磁碟層回滾與 hook（P3-5a 段八，#2473c）

- **`Store.Change`／`Store.Undo`**（`internal/config/change.go`）對齊 Rust `change_at`／`undo_at`：`Change` 回傳寫入前後的 `Config`、寫入前的全文（`Base`）與寫出的全文（`Written`）；無變更時 `Written` 為 nil。`Undo` 先看磁碟是否仍是 `Written`，是就還原全文（或刪掉檔案）；否則重讀、逐鍵撤銷（`undoTable`），合併後的樹先過 `undoEnsureNoNewDuplicates`，再 `renderOwned` 寫檔。
- **接線順序**：寫檔前必須以（合併後的樹、`latest`、`before`）呼叫 `undoEnsureNoNewDuplicates`；`Undo` 已照此順序（`change.go`），撤銷路徑不跑 `ValidateProjection`（同 Rust `undo_from`）。
- **撤銷的稽核與記憶體**（fb-scan 退回修正）：合併路徑先重讀磁碟，設定有變才記一次 `AuditExternalChange`（只改註解不記）；撤銷寫檔的 `AuditWrite` 以**重讀後**的設定為舊值（同 Rust `update_guarded_inner` 的 `g.cfg`），外部改動不會在寫入稽核再記一次。兩條路徑撤銷後記憶體設定都等於磁碟；`Written` 為 nil 的 `Change` 撤銷時不碰磁碟直接返回。測試：`TestUndoAfterAnExternalBotAddAuditsItOnceAndTheWriteWithoutIt`、`TestUndoRestoreUpdatesTheMemoryConfig`、`TestACommentOnlyExternalEditIsNotAuditedAsAChange`、`TestUndoingAChangeThatWroteNothingReturnsAtOnce`；邊界值（`lease_ttl_secs` 10／86400、env 128 筆與 8192 位元組、specialist 的 `track` 只有空白、稽核差異同一顆 bot 只算一次）在 `configcheck/bounds_test.go`。
- **Hook**（`hooks.go`）：`ValidateProjection`（寫檔前、每次編輯都跑，撤銷不跑）、`AuditExternalChange`（重讀發現別人改檔）、`AuditWrite`（Go 自己寫檔後）。預設 no-op。
- **已知差異**：
  - 撤銷插回的 `hosts`／`identities` 列不從寫入前全文取原段（Rust `undo_from`），因此該列的註解與未知鍵不會回來；Go 只用 `ownedText` 重新產生。
  - 不帶 `at`（呼叫端位置），見段十。
  - 無 `AuditReloadUnchanged`（不追蹤 mtime）。
  - 首次寫入的撤銷只在執行中檔案被刪掉時可達：`OpenShadowStore` 遇到不存在的 config.toml 會先寫出預設 config，之後的寫入都有 base；檔案被刪後的那次寫入 `Base` 為 nil，撤銷時磁碟未變就刪檔、變了就回 `ErrChangedAfterCreate`。
  - 逐鍵撤銷後 Go 未擁有的段落一律取重讀後的磁碟值，不參與撤銷。整份重寫過的檔案照樣撤銷：磁碟未變還原全文，變了就逐鍵合併。
  - 撤銷後的檔案 `Base` 為 nil 而磁碟又不符時回 `ErrChangedAfterCreate`。

### 投影驗證（P3-5a 段九，#2473c，`internal/configcheck`）

- `Config` 新增唯讀 `Projects`（`ProjectCfg`／`BotCfg` 只含驗證與稽核要用的欄位）與 `Build`（`section_build.go`，全部欄位與預設同 Rust）。`Build` 自 M15b 起、`Projects` 自 P3-5l 起可寫。`mode`／`host` 用指標區分「沒寫」（Rust 預設 `parent_child`／`local`）與「寫了空字串」。
- `[[hosts]]` 明寫 `ssh_port = 0` 或 `herdr_session = ""` 時不再被換成預設值（對齊 Rust serde：只有缺鍵才補預設），交給驗證拒絕。
- `configcheck.Validate` 逐條對齊 `daemon/src/projection.rs` 的 `check`（訊息字串相同，錯誤型別 `*Invalid`，`Error()` 帶「（config.toml 未變更）」，對應 Rust `ConfigInvalid`）；env／args 錯誤照 Rust `{e:?}` 包成 `Bad("…")`。bot 引用的身份以 `tools.MergeIdentities(…, 專案主機, shell 未知)` 解析，與 Rust `merge_identities(…, None)` 相同。
- `Store.ChangeGuarded`＝`update_guarded_at`：`guard` 在 `ValidateProjection` 之後、寫檔之前；撤銷路徑不跑兩者。
- 已知差異：`daemon_url` 用 Go `net/url` 判斷（Rust 為 WHATWG `url`）。實際會寫的 `http(s)://主機[:埠][/]` 兩邊一致；`http:host`（缺斜線）、埠號超過 65535 這類 WHATWG 會正規化或拒絕的寫法，Go 分別拒絕／接受。

### 寫入稽核（P3-5a 段十，#2473c，`internal/configcheck`）

- `Hooks{Log, FS}` 的 `AuditExternalChange`（WARN「config.toml changed outside this daemon; reloaded before applying update」）與 `AuditWrite`（INFO「config.toml written」）對齊 `config_audit::log_external_change`／`log_write`：欄位 `http`、`bots_before/after`、`removed/added_bots`、`projects_before/after`、`removed/added_projects`、`mtime`（UTC 毫秒 RFC3339）、`size`；檔案讀不到記 `-`。`Log` 為 nil 用 `slog.Default()`，`FS` 為 nil 時 `mtime`／`size` 記 `-`。
- `config.Hooks` 的兩個稽核方法改收 `ctx`：HTTP 呼叫端描述放在 ctx（`WithHTTPCaller`／`HTTPCaller`，沒有就是 `-`），取代 Rust `HTTP_CALLER` task_local；接線時由 auth 中介層在驗證通過後以 `DescribeRequest(r, 驗過的 bot, 驗過的 service)` 設定。
- `DescribeRequest` 對齊 `describe_request`：標頭只取第一個值、非可見 ASCII（`HeaderValue::to_str` 失敗）記 `-`、最多 160 字；`peer` 用 `http.Request.RemoteAddr`。
- 已知差異：不記呼叫位置（Rust `caller`／`noticed_by` 是 `#[track_caller]`）；log 為 slog 格式，清單欄位印成 `[a b]`（Rust 為 `["a", "b"]`）。

## P3 剩餘 C 類路由（P3-5k，`internal/api/cclass`，#2499）

- 只註冊在影子路由（P2 群 `cclass`，`cmd/agents-managerd-go` 尚未 blank import）；`Configure` 前一律轉 Rust。缺依賴的 handler 回 503 `not_wired`，不猜。
- 權限：路由層照 `bot_scope_matrix`（`deps.UserOnly`／`deps.UserAndBot`＋`auth.Check` 的 UserOrAgm），handler 再驗一次；讀不到身份回 403 `principal_unknown`。`GET /api/settings/time-zone` bot 可讀。
- 段一：`settings/time-zone`、`settings/auto-update`、`settings/external-access`、`POST /api/order`、`POST`／`DELETE /api/bots/update-restart`（`GET` 已在 `api/c4`）。
  - 設定寫入走 `ConfigStore`（`config.Store` 的 `Get`／`Update`）；`config.Store` 目前只擁有 `[server]`／`[[identities]]`／`[[hosts]]`，寫 `[agents]`、`[updates]` 會回 `ErrUnportedRewrite`（502），待 5a 擴大擁有範圍。`ErrConfigChangedOnDisk` 對應 409 `config_changed_on_disk`。
  - `external-access` 的 listener 管理在 `ExternalAccess` 介面（server 層），路由只做鎖、本機判斷（`access.IsExternal`）、409 形狀。
  - `order` 的 config 排序走 `ports.ConfigProjection`（`projects[].id`、`projects[].bots[].id`）；`primary` 只寫 `bots.primary_position`。
  - `update-restart` 的閒置重啟排程（`Schedule`／`RunOnce`）以 `DueRestarter` 注入（正式為 `BulkDue{reconcile.Bulk}`）。
- 段二：`/api/hosts/{name}/shells` 系列 8 條（不含 `stream`，WS 在 `/api/` 驗證層之外）與 `DELETE /api/hosts/{name}/shell-identities/{identity}`。
  - shell 白名單、live 複查、關閉確認在 `HostShells` 介面，登入輔助在 `LoginAssist`；路由層做 query 預設與界線（`lines` 1–2000、預設 200、`+N` 照 Rust 接受、重複參數取最後一個）、`CheckText`／`CheckKeys`、`echo=ansi` 送後回讀（讀失敗回 `{"terminal":null}`，不讓送字變成錯誤）、關閉成功才清草稿、登入回應 `Cache-Control: no-store`。
  - shell identity 刪除：路由驗 `kind=claude`、host slug、`cc0`–`cc6`，同一台主機排隊（呼叫端離開就放棄等待）；遠端 worker 與 identity／host fence 在 `ShellIdentityDeleter`。
- 段三：`POST /api/bots/{id}/promote`（UserOrAgm 進 handler 後仍只收使用者；body 解析錯誤先於身份檢查，同 axum 擷取順序）：先查已移交（409 `handed_off`），本體以 `Promoter` 注入並 detach（呼叫端斷線不取消）；Windows 回 422 `unsupported_on_windows`。
  - 同一路徑的其他方法由共用路由層回 405（`Allow: POST`、空 body，同 axum）；群組未開時照舊轉 Rust，bot 在授權層就是 403。
  - 本體 `runners/promote.Service`（對照 `promote.rs`）：定位 session → 複製對話（0600／0700、臨時檔＋硬連結發佈，不覆寫既有檔）→ 寫 `promote` intent → 停 child → 最終同步 → 建 bot（`identityfence.Admit` 之下重驗身份、走 `projection.Service`）→ 種 session → `resume_required` 啟動 → `ChildRetire.RetireExplicitly` → `done`。`is_claude_transcript`／`is_prefix_of`／`copy_dir_private` 用 `transcriptstage`，開來源用 `localfs.OpenRegularFile`。
  - 組裝在 `wire_hosts_promote.go`：intent 的寫入／放棄／完成走 `c.run.reconcile.deletes`（`Begin`／`Abandon`／`Complete`，同 Rust 共用 `delete_intents`），種 session、重試與補完走 `c.run.reconcile.promote`，`reconcileWorld` 的四個 promote 函式也在這個檔。寫入與刪除對話檔前先過 `Service.Allow`（影子模式只准影子目錄內；沒接就拒絕）。
  - 與 Rust 的差異：工作登記在 `appstate.Background`，關機會等它到期限；等不到時 DB 會先關，所以關機期間（`Service.Halting`）的失敗一律不收回、不放棄 intent，留給下次開機補完（Rust 的 task 是直接被丟掉，不會跑到收回那段）。`promote_start_failed` 的 `message` 是 Go 的錯誤字串，不是 Rust 的 Debug 格式。
  - 開機與主機重連的補完由對帳 `Runner` 呼叫 `core.recoverPromoteIntents`，只有 `ModeLive` 才動，影子模式一律略過（影子 DB 裡可能有 Rust 留下的 intent）。
- 段四：`GET /api/hosts/{name}/shells/{pane_id}/stream`（#2544，對照 `daemon/src/shell_stream.rs`）。路由在 `cclass`（`deps.RouteStream`：`SelfAuthenticated`、不經 `/api` 驗證層，也不經 `forwardToRust`，帶 child 等機器憑證由 handler 回 401 `mixed credentials`；守門或資料庫守門沒過時新連線在握手前轉 Rust，連線期間不握資料庫 lease），`Runtime.Stream` 未接時轉 Rust；握手在 `ws.Handler.ServeShellStream`，與 `/ws` 共用連線上限、UI token、Origin、`Revoked` 與 64 KiB 入站上限。拒絕順序同 axum 擷取：路徑參數非 UTF-8（400 `Invalid URL: Invalid UTF-8 in \`name\``）→ 升級標頭 → `bad origin` → `mixed credentials` → `bad token` → 名額 503；`source`／`format` 錯在升級後送 `{"code":"bad_format"|"bad_source","type":"error"}` 就關。
  - `internal/shellstream`：`Hub` 一個 `(host, pane, cols, rows)` 一條讀取迴圈；observe（`herdr.StartObserve`）優先，起不來或一幀都沒給就該 host 冷卻 60 秒改快照輪詢（50ms→1s 自適應，畫面沒變只讀不查身分，每秒確認一次）；回放從最近完整幀起算、超過 1024 幀或 256 KiB 重開 observe；每個觀看者緩衝 16 幀，落後時重送整段回放。wire 鍵序同 serde_json（排序），錯誤碼只給 `not_found`／`upstream`／`bad_request`／`error`。
  - 依賴：`shellstream.Source`（`ObserveCmd`／`ReadQuick`／`GeometryChecked`，對照 `shell::observe_client`／`read_quick`／`geometry_checked`）由 `hostshell.StreamSource` 實作；送字／送鍵成功後經 `hostshell.Effects.BindStream`（接 `Hub.Wake`）叫醒迴圈。與 Rust 的差異：冷卻與登記表掛在 `Hub` 實例上（Rust 是以 `App` 位址為鍵的行程全域）；關機（`Hub` 的 `Background` 結束）時收掉登記、觀看端直接斷線，不送錯誤幀。
## 分享入口 portal 與 SSE（P3-5e，`internal/share/portal`）

移植 `crates/am-share/src/share/portal.rs` 的分享入口：`GET /s/{token}`、`/api/info`、`/api/messages`（GET 歷史、POST 送訊息）、`/api/events`（SSE）與全站 fallback 404。`Portal.Handler()` 回傳整包 `http.Handler`，外層一律套 security headers。

- **token**：先 `core.TokenShapeOK`，形狀不對直接 404、不進 DB；形狀對才搶 8 格查詢名額，滿了 503（不排隊）；DB 錯 503。開／關／錯的 token 一律同一個 404 body。
- **authority 鎖**：讀寫 bot 狀態前先拿 `Locks.LockBot`，鎖內重新解析 token 必須仍指向同一顆 bot，否則 404；送訊息在 bot_for 之後、組訊息之前再過一次，撤銷前已通過查詢的訊息不會落地。
- **可見性**：歷史與 SSE 共用逐字 `VISIBLE_SQL`；SSE 的 user 訊息用 `ShownToShare`、assistant 訊息用同一段 SQL 問 DB，查詢錯就當看不到、不送。輸出只留 `attachments,by,created_at,id,role,text`。
- **SSE**：每分享 4 條（429）、全域 32 條（503＋Retry-After 10）、每分鐘 30 次連線。串流不持有 bot 鎖；每個事件、pending status、kick、Lagged 與 30 秒重查（不被別顆 bot 的 bus 事件重設）都重新拿 authority 鎖，撤銷就結束串流。請求 ctx 結束時 `stream.Close` 釋放 eventbus receiver、kick 訂閱與兩種名額（`-race` 測試覆蓋）。
- **headers**：Host／Origin 只放行 loopback 與 `[share] base_url` 的主機，其餘 403 `bad origin`；`no-store`、`no-referrer`、`nosniff`、COOP／CORP same-origin；X-Frame-Options DENY 與 CSP `frame-ancestors 'none'`，只有 200 且該 token 的 `allow_embed` 開著才放寬。
- **送訊息**：axum `Json` extractor 的 415／400／413（64 KiB）／422 對照；crid、文字清理（tab→空白、控制字元拿掉）、8000 字、20 個附件、stored name 形狀都在扣 rate limit 前檢查；之後依序 storage full（507／不可量測 503）、附件存在（遠端走 `admin.RemoteSite.InboxHas`，本機走 `fsbound.OpenBoundFile`）、authority 鎖、組訊息（`〔分享使用者〕 ` 前綴）。

- **上傳**（`POST /s/{token}/api/upload`）：先驗 token（不讀 body）、搶每分享 4 格（`upload_per_share` 429）、全站 2 格（滿了排進 64 格的隊伍最多等 60 秒，等不到 429），佔到了才扣每分鐘 40 次；之後才讀 body（上限 25 MiB＋64 KiB）。multipart 的 `file` 欄位或原始位元組＋`?name=`；檔名清理（只取最後一段、非英數換 `_`、120 字／228 位元組、outbox 黑名單）、副檔名＋內容判型（OOXML 走 `core.ValidFor`，xls 收 OLE2 或文字匯出）都在 authority 鎖之前；寫入時持 authority 鎖，本機 `inbox/` 以 `O_EXCL|O_NOFOLLOW` 建 0600 檔，配額 300 檔／200 MiB 在鎖內檢查，遠端走 `admin.RemoteSite.InboxWrite`。`Env.WriteInbox` 由 `SiteAttachments` 實作。
- **檔案列表**（`GET /s/{token}/api/files`）：每分享「進行中＋排隊」4 趟（超過立刻 429 `list_per_share`）、單趟鎖排隊最多 60 秒；輪到才重驗 authority 鎖、驗完就放（I/O 不持鎖）。本機用 `outbox.OpenShareDir`＋`outbox.ScanChecked`（嚴格、只列最上層一般檔、帶 inode 版本；任何一步讀不了 503，目錄還沒建是空清單），遠端走 `RemoteSite.OutboxList`。回應只給 `name,size,modified_at,version`，不給倒數；SVG 檢查經 `Deps.SvgCheck`（nil 就略過）。
- **下載**（`GET /s/{token}/api/files/{name}`）：驗完 authority 鎖就放；檔名含 `/`、`\`、開頭 `.`、控制字元一律 404；每分享 2、全站 8 格名額（滿了 429 `download`），活到 body 送完或連線中斷。本機走 `outbox.OpenShareFile`（只認單一檔名、fd 綁定開檔、64 MiB 上限 413、檔頭黑名單 404、不可信目錄 503），遠端走 `RemoteSite.OutboxStream`（主機名額用完 429）。body 由 `sendExact` 送：只送宣告的長度，提早 EOF／讀取錯誤就 `http.ErrAbortHandler` 中斷連線、不補零；遠端每塊重設 `TimeoutStreamIdle`（60 秒）閒置 watchdog，逾時與 client 斷線都呼叫 `Close()`（`Transport.Stream` 的 `Close` 必須能打斷進行中的 `Read`）。`?inline=1` 只對 svg／png／jpg／gif／webp 改成 inline＋正確 MIME＋`InlineImageCSP`。SVG 照片內嵌不在這裡（另一張單）。

缺的地基（以小介面先接，nil 一律 503）：
- `Env.SendShareMessage`：送進 bot 的生命週期（啟動籠子、turn 衝突 409）。
- `Env.ShareStatus`：側欄燈號字串。
- `Env.StorageFull`：分享預算 `budget::is_full`。
- `Env.ShareBaseURL`：`[share] base_url` 設定。
- 監聽器：`CheckListen` 已移植；實際開 share listener 屬接線。
- `Deps.SvgCheck`：`svg_check::spawn_check` 的背景檢查與提醒（`core.SvgTracker` 已移植，排程與送提醒還沒接）。
- `Kick(botID)`：要接到 `admin.KeepDeps.Kick` 與撤銷路徑。

延後：SVG 照片內嵌（`portal_remote_tests.rs` 與 `share_tests` 的下載／列表段），對照見 `reports/go-p3-2495-test-mapping.tsv`。

## P3 herdr 重連復原（#2537，`internal/herdrrecovery`）

- 鎖：`Deps.PassLock` 必須是 reconcile 用的那一顆 `*reconcile.Runner`（全行程只建一顆；`Runner.LockHostPass` 與 `ReconcileHost`／延後與事件觸發的 reconcile 共用同一把 host pass 鎖，對齊 Rust `reconcile::host_pass_lock`），不得另做一張鎖表。`passlock_test.go` 有編譯期斷言與「復原與 reconcile 互相排隊」測試。
- 不重入：`LockHostPass` 回傳帶標記的 ctx，`Recover` 用它呼叫 `Restarter`；`Restarter` 的實作若在這個 ctx 上再拿同一把鎖，`hostLock` 回 `reconcile.ErrHostPassReentry`（記為該顆 failed），不會死鎖。Restarter 的正式實作不應再取這把鎖。
- fence：`Deps.Authority.IsCurrent(fence)` 在開頭、backoff 之後、每次重啟之前各查一次。開頭不是現行（或查詢失敗）回 nil、不取鎖；backoff 之後回 report、`skipped=host_fence_stale`（不算一次嘗試）；重啟途中則停止其餘重啟，已接回的照列，`skipped=host_fence_stale`。

## P3 herdr 一鍵更新與 herdr integration（go-p3，#2481，`internal/runners/herdrupgrade`、`internal/api/hostherdr`）

- 路由在 P2 群 `hostherdr`，`hostherdr.Configure(Runtime{…})` 前（或對應的 service 沒給）一律轉 Rust。權限用 `deps.UserAndBot`＋handler 內的 User 檢查，bot 才拿得到 Rust 的 403 `ui_only`；先解析 body（同 axum 擷取順序），再擋 bot，最後才查主機（`herdr-update` 的 Rust 先查主機，bot 帶不存在的主機時 Rust 回 404、Go 回 403）。
- `POST /api/hosts/{name}/herdr-update` → `herdrupgrade.Service.Start`（對照 `herdr_upgrade.rs`、`herdr_upgrade/real.rs`）：檢查與佔位後 202，流程用 `Tasks.Go` 在背景跑，最後推 `herdr_update_done`。
- 進行中的那一筆在 `herdrupgrade.Registry`（每個行程一顆，沒有依賴，可以比 `Service` 先建）：`IsRunning(host)`（cli-update）、`Gate()`（送出入口，只在 `stopping`／`restarting`／`rolling_back` 回 true）、`RunningList()`（`/api/state` 的 `herdr_updates`）、`HerdrUpgradeRunning`（`herdrrecovery.Maintenance`）。
- 動機器的步驟在 `Ops`；正式實作 `RealOps.For(ctx, host)`，每次執行都向 hostauth 取現行 fence 再交給 `ports.HostExecPort`。更新途中重連換代不會讓還原失敗；SSH 目標（`ssh`／埠／`ssh_opts`）被改掉就不再執行。
- 關機：換 binary 之前取消就結束、關窗口、什麼都不動；開始換之後改用 `context.WithoutCancel`，不會停在「換了但沒還原」。
- `cmd` 接線（`wire_hosts_cli.go`、`wire_hosts_herdr.go`）：`Registry` 全行程一顆（`c.hostUp.registry`），送出入口的 gate 是包在 `rt.Maintenance` 外的 `herdrSendGate`（先看 `Registry.Gate()`，再看維護窗口）。`Service` 的 `Windows` 是介面（`OpenAs`／`CloseAs`），組裝端給 `c.maint.svc`（`internal/runners/herdrmaint`，行程唯一的窗口）。重啟、通知、instance 或窗口的依賴有缺時，`hostherdr.Runtime.UpgradeGaps` 不為空，`herdr-update` 轉 Rust。
- 維護窗口只有 `internal/runners/herdrmaint` 一份（對照 `runners/herdr_maintenance.rs`）；`herdrupgrade` 只留 `MaintenanceWindows` 介面與 `Window` 型別。
- `Bots.RelayToParent` 只送一次（`prompt_relayed_queueable`，sender 是 daemon、lane 是 relay）；12 次、間隔 10 秒的重試在 `Service`。
- `internal/runners/herdrintegration`（對照 `herdr_integration.rs`）：`Service.StatusJSON()` 回 `GET /api/integration-updates` 的整份 JSON（Rust `get_status` 同形狀，不觸發抓取），該路由在 `hostherdr`（`UserAndBot`）；`POST /api/hosts/{name}/herdr-integration` 走 `Service.Install`。`Service.Run(ctx)` 是巡檢迴圈（先等 60 秒，之後每輪隔 600 秒：`Sweep` 再 `AutoInstall`），已掛進 core loops，名稱用 `LoopName`；行程唯一那顆在 `c.hostHerdr.integration`，GET 與 POST 兩條路由都用它。
- 自動安裝只有 grok／antigravity-cli，每主機每家每個行程一次；狀態都在同一顆 `Service`，路由與迴圈必須共用它。安裝開始後不因請求斷線而中止。

## 專案與 bot 的可寫模型、config→DB 投影（P3-5l，#2510）

### 段一：`[[projects]]`／`[[projects.bots]]` 可寫（`internal/config/projects.go`、`internal/tomltext`）

- `ProjectCfg`／`BotCfg`／`DeputyCfg` 的欄位、順序與省略規則逐欄對齊 Rust am-config：`tomltext.Encode` 的輸出與 `toml::to_string_pretty` 逐位元組相同（fixture `projects` 三個變體，`TestProjectsEncodeMatchesRustTomlPretty`）。缺鍵時的預設照 serde：`mode = "parent_child"`、`host = "local"`、`specialist_dispatch`／`manager_use`／`inject_hooks`／`auto_approve` 為 true、`deputy.after_sec = 180`；`path`、`label`、bot 的 `name`、`kind`、`deputy.bot_id` 缺了載入失敗（`missing field`）。
- 與 Rust 相同：任何一次寫入都會把每個專案與 bot 的必寫鍵補齊（`mode`、`host`、`manager_use`、`args = []`、`autostart`、`inject_hooks`、`auto_approve`），沒有 bot 的專案寫 `bots = []`。
- 擁有範圍：`owned.go` 的 `Owned` 多了 `projects`（十個專案鍵、`deputy` 兩個鍵、`role_policy` 與 `bots.runtime_override` 整棵、`bots.env` 的子鍵、二十四個 bot 鍵）。其餘鍵（打錯字、新版欄位、退役的 `executor_pool`／`executor_grants`／`pool_entry`／`instruction_files`）是未知鍵，連註解原樣保留；刪掉的專案或 bot 連同它的註解與未知鍵一起拿掉。
- 巢狀陣列表：`tomltext` 的掃描把 `[[projects.bots]]` 掛在所屬的 `[[projects]]` 元素底下，逐個專案各自比對（依 `id`、`name`＋`host`、`label`＋`path`、`name`、`label`），所以 bot 不會跨專案配對。新增的表帶著新文字裡的前置空行（同 toml_edit 的 decor）；新的子表插在同前綴兄弟表之後（`[projects.role_policy.advisor]` 接在 `…manager` 後），沒有兄弟就接在該元素最後（`[projects.deputy]` 在 bot 之後）。fixture 的十三個巢狀案例由 `testdata/fixture_gen`（Rust toml_edit）產生。
- 重新排序：同一組元素在檔案裡相鄰時，整段（含前面的註解與未知鍵）照新順序搬動。**與 Rust 的差異**：Rust 這時合併後重新解析不等於目標，退回整份重寫（註解與未知鍵全失）；Go 改成搬段落、註解留著。同組元素之間夾著別的表時無法搬，照 Rust 整份重寫。
- JSON 形狀的值（`role_policy`、`runtime_override`）：`config.JSONValue` 把 `json.Number`、`int` 等整數正規化成 `int64`（同 BurntSushi 解碼結果），`nil` 值的鍵拿掉；呼叫端解 JSON 要用 `UseNumber`，否則整數會以 float 寫出（`200000.0`）。空的 `bots`／`args`／`env`／`role_policy` 一律正規化成 nil，`Store.ChangeGuarded` 在 `edit` 之後、比對之前套用（`canonicalProjects`），所以呼叫端給空 slice 或 nil 都一樣。
- `ProjectCfg.ClearInvalidDeputy` 對齊 Rust `clear_invalid_deputy`；`NewProject`／`NewBot` 帶 Rust `Default` 的值。

### 段二：config→DB 投影（`internal/projection`）

- `Service{Config, Store, Owned, Log, NewID, NewToken}` 對齊 `daemon/src/projection.rs`：`ProjectAtStartup(ctx, allowBulk)`＝`project_config_at_startup`、`UpdateAndProject(ctx, f)`＝`update_and_project`、`DeleteFromConfig(ctx, target)`＝`delete_from_config`（回傳 `Deleting`）。三者共用一個行程內臨界區（Rust `PROJECTION` mutex）；等待臨界區時 ctx 取消就放棄，進去之後的撤銷用 `context.WithoutCancel`。
- 流程同 Rust `write_then_project`：`ChangeGuarded`（編輯＋`normalize`，guard＝位置判重＋刪除閘）→ 一個寫交易投影 → 失敗就 `Store.Undo`。`normalize` 補 id、trim host 的 `ssh`／`herdr_session`、`ClearInvalidDeputy`。
- 只寫 shadow DB：全部經 `db.CoreStore.Write`。SQL 常數（upsert 專案／bot、補對話、軟刪、讓出位置與名字、窗口內已刪 bot）與閘門常數由 `TestProjectionSQLMatchesTheRustSourceVerbatim` 對 `daemon/src/projection.rs` 逐字守門（`scripts/ci-rules.tsv` 已把該檔對到 go）。`db.LiveBots`／`db.LiveProjects` 的排序同 am-base。
- 刪除閘：一次最多少 1 顆 bot、3 個專案或三成；60 秒窗口內已軟刪的 bot 併計；`AM_ALLOW_BULK_DELETE=1`（`BulkDeleteAllowedByEnv`）只放行開機那一次的專案門檻，不放行 bot；supervisor 名下的 bot（`Owned.Owns`）任何情況都不軟刪。拒絕時回 `*ProjectionRefused{Detail, Bots, Projects, SupervisorChildren, BotLimitExceeded}` 並呼叫 `OwnedSource.OpsAlert`（`supervisor_bot_removal_refused`／`projection_removal_refused`）。訊息字串同 Rust。
- 錯誤對應：`Err`＝`projection_err`（409 `projection_refused`，帶 `config_written:false`、`bots`、`projects`）、`CfgErr`＝`cfg_err`（409 `config_changed_on_disk`、400 `config_invalid`、其餘 502）、`DeleteErr`＝`delete_in_config`（409 `not_in_config`／`delete_refused`）。
- 撤銷時取回原文：`tomltext.Reinsert`／`MergeTree`＋`config.render` 對齊 Rust `removed_rows`。撤銷要插回的專案或 bot（依 `id`）已不在檔案裡時，先從寫入前的全文取它原本的整段（註解、未知鍵）放回，再照常合併。
- `[[identities]]` 空的 `env`／`args` 與缺鍵視為相同（寫回後比對用），否則有 identity 的檔案改 projects 會被當成需要整份重寫。
- 接線待辦（P3-2 之後）：`OwnedSource` 由 supervisor 的 `load_owned` 與 `ops_alert` 實作；開機呼叫 `ProjectAtStartup(ctx, BulkDeleteAllowedByEnv())`；config store 要先 `SetHooks(configcheck.Hooks{…})`。
- 已知差異：告警與 log 不帶呼叫位置；`runaux.CanonicalModel`／`config.NormalizeEffort` 取代 Rust 的同名正規化。

### 段三：給其他套件用的介面

- `projection.Port{Service, Mode}` 實作 `ports.ConfigProjection`（`UpdateAndProject(ctx, fn func(cfg map[string]any) error)`）：map 是 `config.Tree` 的結果，鍵名就是 TOML 鍵（`projects[i].bots[j].name`…），改完由 `config.FromTree` 轉回再走同一條 `Service.UpdateAndProject`，刪除閘與撤銷都相同。
- `internal/api/core`（#2501）的 `ConfigWriter{CreateProject, PatchProject, RestoreProjectPath}` 是用例層介面，參數是 core 自己的型別（`NewProjectCfg`、`ProjectPatch`、`Relocation`），錯誤也是 core 自己的 `*ProjectionRefused`／`*ConfigInvalid`／`*NotInConfig`／`*DeleteRefused`。本套件不匯入 core（方向相反），接線時要一層薄轉接：三個方法各自呼叫 `Service.UpdateAndProject(ctx, func(*config.Config) error)` 改 `Projects`，再把 `*projection.ProjectionRefused`（同名欄位 `Detail`／`Bots`／`Projects`）、`*configcheck.Invalid`、`*projection.NotInConfig`、`*projection.DeleteRefused` 轉成 core 的型別；`config.ErrConfigChangedOnDisk` 兩邊是同一個值，不用轉。core 的 `cfgErr`／`projectionErr` 與本套件的 `CfgErr`／`Err` 產生相同的回應本文，擇一使用即可。

## 專家專案的成員（`internal/api/core/members.go`，#2564 P6）

- 路由（`core` 群組，收使用者與 bot；child 由認證層拒絕）：`POST /api/projects/{id}/members` 增聘成員、`POST /api/bots/{id}/member` 把 child 原地轉成成員。檢查順序與錯誤本文照 `daemon/src/api.rs` 的 `hire_member`／`validate_fork_source` 與 `daemon/src/expert_member.rs`。
- 增聘走 `createBot` → 以使用者身分 `patchBot` 角色與專長 → 有 `fork_from` 才寫設定檔。後兩步失敗時不收回已建立的 bot（同 Rust）。
- 轉成員先寫設定檔，再在一個寫交易裡改 `bots`（有帶 `session_id` 才改最近一段 run）；交易失敗就把設定檔那筆收回。設定檔寫成之後，請求中斷不會取消改 DB 與收回。成功才送 `bot_changed`。
- 轉 Rust 的條件：`core` 群組沒開，或 `api/core` 沒有 `Configure`。已 `Configure` 但缺依賴回 503 `not_wired`（`what=members`）：兩條都要 `Store`、`Emit`、`Config`，增聘另外要 `Creation`、`Patching`。目前 `wireAPI` 已給 `Creation`，`Config`、`Patching` 還沒給，群組開了兩條都回 503。
- `ConfigWriter` 的 `AddBotEntry`／`RemoveBotEntry`／`SetBotForkFrom` 由 `projection.Service` 的同名方法實作（`internal/projection/members.go`），轉接層只需把錯誤轉成 core 的型別。

## 分享 bot 的 SVG 照片內嵌與背景檢查（#2511，`internal/share/compose`、`internal/share/svgcheck`）

對照 `crates/am-share/src/share/{compose,svg_check,remote_io}.rs` 與 am-base `outbox.rs` 的 `share_file_read_with_limit`。測試對照：`reports/go-p3-2511-test-mapping.tsv`；三個 Rust 檔已在 `scripts/ci-rules.tsv` 列為 `daemon,go`。

- `compose`：`EmbedWith`／`Embed`／`WantsEmbed`／`SafeRel`／`ReferencedRels`／`IsCached`，掃描、href 改寫、`unescape`、`percent_decode`、`safe_rel`、兩個候選路徑、快取（鍵含 scope／inode／大小／mtime 奈秒，64 MiB FIFO；讀取階段失敗不快取、`not_found` 與壞圖要快取）與所有上限（每張 40 MiB、16 張、32 次嘗試、單張 URI 4 MiB、整份 24 MiB、8192×6144 像素、單邊 16384、解碼配置 256 MiB）逐條照 Rust，失敗理由字串相同。`PhotoSource` 有三個實作：`LocalSource`（`fsbound.OpenBoundFile`：O_NOFOLLOW、擋硬連結）、`PrefetchedSource`（scope＝`authority\0workspace`）、記錄用來源。`Slots`＝`COMPOSE_SLOTS`（1 格，等 `ComposeWait` 10 秒）。
- `EmbedLocal`（送出端用：沒資料夾或沒有 `<image` 原樣、拿不到名額回 `LocalBusy`）與 `EmbedRemote`（`photo_stats` → 跳過已快取與超過 40 MiB 的 → `photo_fetch` 每張 40 MiB、合計 64 MiB，抓取失敗全標 `read_failed`）。
- `svgcheck`：`Checker.CheckFile`／`Checker.SpawnCheck`；`SpawnCheck` 的簽名就是 portal `Deps.SvgCheck`（`func(botID string, files []core.SvgListFile)`），以方法值接上。讀檔走 `OutboxReader`：遠端 `RemoteSite.OutboxRead`，本機或不是分享 bot 時走新的 `outbox.ShareFileReadWithLimit`（必須只有一段、owner uid、fstat 超過上限即拒、withheld 回 not found），site 查不到當 unavailable。`AlreadySentIn` 照 Rust 的 SQL，查詢失敗當作已送。`TooLarge` 不 forget，其他讀檔錯誤與提醒失敗會 forget，下次清單再查。

### 已知差異

- 影像編解碼用 Go 標準庫＋`golang.org/x/image`（`draw.CatmullRom`、`webp`），不是 Rust `image` crate：縮圖尺寸（`resize_dimensions` 的四捨五入）、EXIF 方向（JPEG APP1／PNG eXIf／WebP VP8X EXIF，II／MM，tag 0x112 型別 3 數量 1，值上限 255）、有透明才 PNG、JPEG 品質 85 都照 Rust，但輸出位元組不同（重取樣與 JPEG 編碼器不同），測試只斷言語意（尺寸、MIME、理由、快取與次數）。
- Go 的 `x/image/webp` 不解動畫 WebP，Rust 取第一格；Go 會標 `decode_failed`（較嚴）。
- 解碼配置上限以 `DecodeConfig` 的色彩模型估每像素位元組；Go 把 8 位元灰階＋透明 PNG 當 NRGBA（4 位元組，Rust 是 2），只會更早拒絕。
- 遠端 authority 用 `HostID#Generation`（Go 的 `HostFence` 沒有 Rust `authority_scope` 的連線指標）；同名主機重新指向後 generation 會變，快取一樣隔離。
- 解碼次數計數器是套件層級（Rust 是 thread-local）；相關測試不平行。

### 未接線

- `Deps.SvgCheck` 由組裝端以 `svgcheck.New(env, tracker).SpawnCheck` 接上；`RemindBot`（以 daemon 名義送後台訊息）由組裝端提供。

### portal 送出端（`internal/share/portal/svgembed.go`）

照 Rust `portal::file`：副檔名是 `.svg`（不分大小寫）就內嵌，不論有沒有 `?inline=1`；`SiteAttachments.OpenShareFile` 在 `ShareDownload` 上掛內嵌函式，`Portal.embedSVG` 先以 `sendExact` 收齊宣告的長度（遠端仍走圍籬讀取與閒置看門狗），收完即關來源、放掉主機下載名額，再內嵌。
- 本機（`embed_photos`）：沒有 `<image` 或查不到工作目錄就原樣送；拿不到全域名額（等 10 秒）回 503。
- 遠端（`svg_response`）：收不齊、或收完時主機 authority 已不是現行的，回 503；否則 `EmbedRemote`。
- 兩邊都以內嵌後的長度設 `Content-Length`（Rust 本機是拿掉 `Content-Length` 改分塊送，內容相同）；之後才套 `?inline=1` 的標頭。原檔不改。

## P3-4n 後半：runs／turns／messages／prompt／stop／hooks 路由（#2502，`internal/api/core`）

- 只掛 shadow router：寫入路由群組 `core`（`AM_GO_P2_GROUPS`）預設關閉，不切 7788；`Configure` 前一律 `deps.Proxy` 給 Rust。
- `Runtime` 按領域拆：共用欄位與 `Configure` 在 `runs.go`，其餘內嵌自 `runtime_bots.go`、`runtime_life.go`、`runtime_proj.go`；新依賴加在自己領域的檔，必填的寫進該檔的 `ready()`。Go 1.27 可直接用內嵌欄位當複合字面值的鍵，組裝端照寫 `Runtime{Stop: …}`。
- 已移植：`POST /api/bots/{id}/stop`（有停到 run 回 200 `{}`、沒有 204）、`/interrupt`（選填 `turn_id`）、`/abort`（`expected_run_id`／`expected_turn_id` 要成對）、`/send-queued-now`（只限使用者）、`POST /api/turns/{id}/withdraw`（使用者回原文與附件；派出它的 bot 回 `{"withdrawn":true}`）、`/abandon`。
- 權限：bot 能不能呼叫由 `auth.Middleware`（`policy_table.go`，對照 `bot_scope_matrix.rs`）判；stop／interrupt／abort／abandon 為 user_or_agm，withdraw 為 user_only 加派工者例外，send-queued-now 為 user_only。child 一律回 403 `child_scope_denied`。
- 錯誤回應照 Rust `LcError::into_response`：`NotFound`→`{"error":"not_found","what"}`、`Bad`→`{"error":"bad_request","message"}`、`Upstream`→502、`Unavailable` 帶 `Retry-After`（`retry_after_secs`，預設 10、至少 1）。axum 的拒收回應由 `internal/api/axumjson` 的 `Read`／`ReadOptional`／`DecodeForm`／`DecodeQuery` 產生（`internal/api/axumbody` 寫出）：查詢字串與表單的所有拒收（重複、缺欄、i64 格式）與 JSON 的 415、413、400、422 都由 Go 逐字回；`/api` 底下的 400／415／422 照 Rust `json_rejections` 包成 `{"error":"bad_request","message"}`，413 與 `/api` 以外是純文字。JSON body 由 `serde.go`／`decode.go` 照 serde_json、serde_path_to_error 的讀取順序解到 Go struct，訊息含欄位路徑與行列；Rust struct 名與 `deny_unknown_fields` 寫在空白欄位的 `serde` tag，`#[serde(default)]` 寫成 `serde:"default"`，欄位順序要與 Rust 宣告相同（陣列形式照順序對應）。訊息超過 64 KiB 時 `message` 是空字串。只有讀 body 中途斷線（Rust 訊息帶 hyper 內文）轉 Rust，body 由 `readBody` 還原。脫離請求的工作（刪除、啟動、重啟）走 `detach.go`，一律經 `Runtime.Tasks`，panic 回 502。
- `POST /api/bots/{id}/prompt`：使用者帶 `relay_from` 時沒有 bot token，照 `relay_auth` 一律拒絕（`prompt_relay_claim.go`）。child 憑證轉 Rust；bot 路徑見下方 #2542 條目。使用者的 `reply_quote` 由 Go 照 `reply_quote_route.rs` 解析：時區讀 `Agents.AgentsFresh`，讀不到就回該錯誤（未接時 503 not_wired），不退回預設時區；時區名無效才照 Rust 退回 Asia/Taipei。依旗標選 lifecycle 入口與 Rust 相同：`submit_draft`→`SubmitComposerDraft`、`start_if_stopped`（無 send_now／clear_draft）→`PromptStartingOrQueue`、`queue_if_busy`（無 clear_draft）→`PromptFromAPIQueueIfBusy`、其餘→`PromptFromAPI`；`share_reply_visible` 只對分享 bot 記 `share_reply_visible`。
- 讀取與輸入：`GET /api/search/messages`（agm_gate；SQL 與 Rust 逐字，snippet 照 Rust 的字元小寫規則含 `İ`、詞尾 `Σ`）、`GET /api/bots/{id}/composer-draft`、`POST /api/bots/{id}/keys`（`shell::check_keys`，錯誤訊息的鍵名照 Rust `{:?}` 格式，`axumjson.RustDebug`）、`/text`（`shell::check_text`；`record` 回 `message_id`）。三者只限使用者。`GET /api/bots/{id}/messages` 已在 `internal/api/c4`。
- `POST /hook/{provider}`：與 Rust 一樣在 `/api` 認證層之外、靠 `X-AM-Bot-Token` 對 body 的 `bot_id` 自證（`deps.SelfAuthenticated`：仍受群組開關、child 憑證轉 Rust 與 Rust 就緒檢查，但不套 auth middleware）。判斷用 `hookrecv.AdmitHook`：讀 bot 失敗視同不存在（401）、已刪 410、provider 不符 409 並帶 `bot_kind`／`provider`；StatusLine 交 `HookSink.OfferStatusline` 回 200 `{}`；其餘寫進 `hook_events`（`hookinbox.Inbox`）完成才回 200 `{"stored":…}`，寫入失敗 503。
- `POST /relay/spawn/{begin,finish,abort,claim}`、`/relay/pane`、`/relay/announce`（#2544，`api/core/relay_routes.go`）：同 `/hook` 走 `deps.SelfAuthenticated`，邏輯在 `runners/relay`（`Spawn*`、`RelayPane`、`RelayAnnounce`，對照 `credential_spawn.rs` 與 `api.rs` 的 `relay_pane`／`relay_announce`／`relay_target_run`）。表單照 axum `Form` 收（`axumjson.DecodeForm`）：第一個 `Content-Type` 是可見 ASCII 且區分大小寫地以 `application/x-www-form-urlencoded` 開頭、2 MiB 內，鍵值用 `from_utf8_lossy` 解碼；媒體型別不符 415、過大 413、重複或缺欄 422，都由 Go 回純文字；`begin`／`finish`／`abort`／`pane` 的 child 憑證由 `spawnActor` 驗，`claim`／`announce` 帶 child 憑證時轉 Rust。影子守門：`Runtime.Relay` 沒接或 `relay.Deps.RouteProblem()` 非空就整條轉 Rust——依賴缺一（Store、Locks、Gate、Policy、Roles、Hosts、Support、Watch、Sessions、Relays）、`Mode` 不是 replay（go-p3 只接影子，live 也轉 Rust）、或 Hosts／Support／Watch／Sessions／Herdr 沒標 replay 的 `PortMode` 都算；Store 只收影子寫池，所以影子模式不碰正式 DB。這組路由不用建置名額。`relay_policy`（`relay.Policy`）尚未有 Go 實作，接線時要補上，否則 announce 一律 503 `authorization_unavailable`。
- `GET /api/relay-requests`（`relay_requests.go`）：CTE 查詢逐字照 Rust（caller 參與、origin 鏈三層、open／active 篩選、followup 視窗），標題用 `relaytitle`，followup 由 `FollowupViewer`（`runners/relay.Deps.FollowupView`）提供，phase 規則照 `active_phase`。 依賴缺時的轉 Rust 規則同 `/api/relay/resolve`。
- `GET /api/relay/resolve`（`relay_resolve.go`）：`bot:<id>`、`bot:cluster:<名稱>`、`bot:auto:<tier>[:<track>]` 與名稱／agent／pane 三段候選查詢照 Rust（SQL 逐字），每個候選過 `relay.Policy`（`relaypolicy.Policy`）；挑人用 `ClusterSource`（`expertcluster.Deps`，#2532），剛啟動的 child 找不到時經 `HostReconciler` 立即 reconcile 再查；host session 由 `HostSessions` 提供。只收 bot 與 child principal。 Policy／Cluster／Sessions／Reconcile／Followups 五個 port 不列為 `Configure` 必填；缺任一（含具型別 nil）時 `GET /api/relay/resolve` 與 `GET /api/relay-requests` 兩條都整條轉 Rust（`relay_views.go`），不以替身回資料。
- `POST /api/bots/{id}/recheck-status`（`runs_recheck.go`）：路由與回應形狀照 Rust，判定交 `Rechecker`；runner 本體（觀察畫面、hook 等待、reconcile、補 poller、composer 警示）在 `runners/recheck`（#2543）。api/core 尚未 Configure 時由 `ready()` 整條轉 Rust；Configure 後（W7 `wireAPI`）由 Go 回，依賴缺項回 503 not_wired，不轉 Rust（影子請求若轉 Rust，會讓 Rust 對實機 bot 重判）。
- 段十一（`bots_s11.go`，測試對照 `reports/go-p3-2502-s11-test-mapping.tsv`）：`POST /api/bots/{id}/keep-warm/skip`（body `{"skip":bool}`→`KeepWarmSkipper`＝`keepwarm.Service.SkipRoute`，回 `{"keep_warm_skip"}`）、`POST /api/bots/{id}/compact`（`Compactor`＝`prompt.Slash.Compact`，expected run 一律 nil）、`POST /api/bots/{id}/suggestion/accept`（只限使用者；`client_request_id` 去空白後照 `request_id::validate`，缺或空白換新 ULID，再交 `SuggestionAccepter`＝`prompt.SuggestionAcceptor.Accept`）、`GET /api/bots/{id}/terminal`（`source`／`lines`／`format` 照 Rust：重複參數取最後一個、`lines` 照 `u32::from_str` 後 clamp 1..2000、ansi 不接 detection；pane 讀取經 `TerminalSource.ClientForRun`，`*herdr.Client` 即滿足 `TerminalClient`）。權限由 `policy_table`（compact／keep-warm 為 user_or_agm、suggestion 為 user_only、terminal 依 bot 路徑範圍）。body 拒收規則同本節開頭，terminal 的查詢字串照 `HashMap` 收、不會被拒；依賴未接回 503 `not_wired`。四個依賴都是選填欄位，`Configure` 不強制，組裝端未接前 `p3_pending.tsv` 照列。
- `GET /api/bots/{id}/pending-question`（`pending_question.go`，對照 `daemon/src/runners/pending_question.rs`）：只限使用者。bot 或 active run 不存在回 404；codex 交 `CodexAsync`（`codexasync.Observer.Snapshot`），題目轉成 claude 的 `questions` 形狀並帶 `async_screen`；claude 以外回兩個 null。claude 本機 bot 經 `PendingLocal` 做路徑守門並讀檔尾（`pendingquestion.TailBytes`，fresh）；遠端 bot 交 `PendingRemote`，實作是 `pendingquestion.Remote`（對照 `pending_question_remote.rs`）：讀前讀後都核對 run（starting／running、bot、started_at、pane、bot 的 host）、host fence 與 herdr 回報的 live session，讀取中任一項變了就丟掉結果；同一個 run、fence 與 session 4 秒內共用一次讀取（失敗與逾時也算；同時進來的排隊），最多留 256 格；只有真的讀了才算 fresh。投 Jev 後的現讀走 `Remote.RemotePendingTail`，不經快取。生產端依賴由 `observewire.NewPendingTailDeps` 組（herdr session、`ClaudeRoots`、`transcript.ClaudePendingTailForSession`），影子模式的 hostexec 是 replay 埠，讀不到遠端。題目由 `pendingquestion.PendingAskEntry` 判定，Jev 建議交 `Jev`（`judge.Service.HintFor` 的轉接）。四個依賴都是選填：走到的那條路缺依賴就回 503 `not_wired`，不轉 Rust；整個 core 未設定時才轉 Rust。遠端 codex 的 rollout 由 `remoterollout.Reader.RemotePending`（對照 `codex_async_question_remote.rs` 的 `pending`）實作 `codexasync.Rollouts.RemotePending`：整段 2 秒上限、SSH 1 秒，key 為 run／started_at／pane／host 授權（HostID＋Generation）／session，成功與失敗都快取 20 秒（`Deps.Now` 可換時鐘）；同 key 單飛，等鎖逾時不動快取，呼叫端取消時保留開讀前寫下的負快取；槽位上限 256，滿了先清閒置且過期的，仍滿就不讀。讀前讀後都核對 run、host 與 live session，CODEX_HOME 照 launch 時的身分與 env（`launch_rev` 對不上不讀）。影子模式的 HostExec 是拒絕埠，讀取失敗降級成只回畫面題數。
- `GET /api/bots/{id}/api-usage`、`GET /api/bots/{id}/turns/{turn_id}/api-timeline`（`api_usage.go`，對照 `daemon/src/api.rs` 的 `api_bot_usage`／`api_bot_turn_timeline`）：只限使用者，唯讀。bot 不存在或已刪回 404 `bot`；不是 API kind 時前者回 400 `not_api_bot`、後者回 400 `only claude-api bots have api timeline`；回合不存在或不屬於這顆 bot 回 404 `turn`。SQL、usage 兩種語意（openai 的 `input_tokens` 扣掉 `cached_tokens`／`cache_write_tokens`）、context 與 cache 倒數在 `internal/apibot/turncost`，欄位解碼照 sqlx（型別不符回錯、非 Option 欄位的 NULL 取零值）；時間軸列也在那裡讀，組裝交 `timeline.Build`。用量要 `Runtime.APIUsage` 的 `Config`（`*config.Store`）與 `Stuck`（`runner.Sweeper`），缺任一回 503 `not_wired`；時間軸不需要依賴。對照表 `reports/go-p3-2482-usage-test-mapping.tsv`。
- `GET /api/bots/{id}/api_fresh_target`、`POST /api/bots/{id}/api-session/retire`（`api_retire.go`，對照 `daemon/src/api.rs` 的 `api_fresh_target` 與 `daemon/src/api_bot_retire_route.rs`）：只限使用者。前者一律 200，`availability` 為 `available`（附 `session_id`／`generation`）／`none`／`unavailable`。後者依序：欄位不合 400 `api_fresh_target_required` → 預查找不到 404 `api_session_not_found`、generation 不符 409 `api_fresh_target_mismatch` → 交 `Native.ExplicitRetire`（bot 鎖、停 owner run、交易內重新驗證與證明、刪 session）；忙碌、待決、儲存、未確認一律 502 `api_retire_*`。body 讀成任意 JSON（多餘欄位忽略）。接線在 `wire_api_retire.go`（`c.apibot.native`）；退役前先過 `apiStops.gate`，停止 API bot 要的依賴沒接就回 503 `not_wired`，不進核心。
- `POST /api/bots/{id}/login`、`/low-priority`（`bots_slash.go`，user_or_agm）：login 交 `BotLogin`（`prompt.Slash.Login`）；low-priority 先讀 bot（`db::bot`，不濾已刪；沒有回 404 `bot`）再交 `LowPriorityPress`（`internal/lowpriority/lpops`，對照 `low_priority_ops::press`），回 `{"action":"start"|"stop","run_id"}`。兩者共用 `prompt.Slash.gatedTyping`：握 bot 鎖、kind 沒有指令回 400 `*_unsupported`、沒有 run 回 409 `not_running`（只帶 bot_id）、`SlashGate` 擋下回 409（帶 run_id）、先 `MarkPaneTyped` 才打字。`lpops.Press` 用 `TryLimitHitForBot` 的 until（讀不到當沒有）、送成功才 `MarkStarted`／`MarkStopped`，並經 `Spawner` 脫離請求、2 秒後讀 active run 的 pane（`recent_unwrapped`、160 行）寫回 `lowpriority` 狀態。`Runtime.Login`／`LowPrio` 未接回 503 not_wired（不轉 Rust）；`configured_auto`／`on_claude_limit_hit`／`state_json` 尚未移植。對照表 `reports/go-p3-2502-s12-test-mapping.tsv`。
- `POST /api/bots/{id}/attachments`（`attachments.go`，對照 `api.rs` 的 `upload_attachment`／`upload_slot` 與 `attach::save`）：只限使用者；原始位元組一次一檔（非 multipart），同時上傳上限 4（滿了 429＋`Retry-After: 2`），body 上限 `MAX_BYTES`（50 MiB）＋4096、超過回 413 純文字，介於兩者之間由 handler 回 400；`name` 照 `form_urlencoded`（同 key 後者勝、`from_utf8_lossy`），`Content-Type` 取第一個值、非可見 ASCII 當沒帶；`clean_name`／`safe_stem`／`ext_for`、檔名 `<ulid>-<stem>.<ext>`、staging→ready／failed 的 row 流程都照 Rust。寫檔交 `AttachmentFiles`。缺少檔案埠或 `PortMode` 與 API 執行模式不符時回 503 not_wired（what=attachments）；影子實作 `ShadowAttachments` 對真專案目錄唯讀檢查：專案目錄要存在且是目錄，`.agents-manager` 與 `attachments` 若已存在必須是真目錄（Lstat，symlink 或一般檔案就回 502、row 標 failed，同 Rust 的 `create_bound_dirs`）；位元組寫到影子根的 `attachfs/<專案絕對路徑>/.agents-manager/attachments/`（逐層 Lstat 拒 symlink），影子模式只寫本機附件。Unix 正式組裝用 `LiveAttachments`，本機寫入專案的受限附件目錄，遠端先存資料目錄內的副本，再用主機世代 fence 傳入遠端專案。遠端傳輸失敗時回收本機副本，以同一張 fence 嘗試回收遠端檔案，留下 failed row 供清理迴圈重試。預覽沿用本機檔案或遠端的本機副本。
- 引用回覆（`messages_reply.go`，對照 `daemon/src/reply_quote_route.rs`）：使用者 prompt 帶 `reply_quote` 時查被引用訊息、套 `clean_quote`／`who_for_role`／`when_label`（使用者時區由 `AgentsReader` 讀），結果交 `RelaySrc.ReplyJSON`；拒絕回 400 `{error,reason,sent:false}`。bot 帶引用回 400 `reply_quote_user_only`（#2542）。
- relay 來源驗證（`internal/relayauth`，對照 `crates/am-supervisor/src/relay_auth.rs`，#2542）：`relay_from` 只是來源標記；`daemon` 403、自己 400、帶了 token（含空白／非可見 ASCII）對不上或 bot 不存在一律 403 mismatch、活 bot 沒帶 403、不存在沒帶 400；token 以常數時間比對 `hook_token`。responder 原有一份同規則的 `Authenticate`（沒有正式呼叫端）已刪，唯一實作是 relayauth。
- expect_result 請求紀錄（`internal/relay/expectreq`，對照 `api.rs` prompt_bot 的 expect_result 段，#2542）：既有查詢、`INSERT OR IGNORE`＋群集 NOT EXISTS、重讀比對內容（不同回 409）、讀狀態、失敗／接 turn 的 UPDATE 逐字照 Rust；`Create` 以 `relay.Locks` 持 `relay-request:<id>` 鎖到呼叫端 Unlock，origin 用 `relay.OriginRequestFor`。
- 自動啟動成員（`api/core/relay_member.go`，對照 `ensure_relay_member_ready`，#2542）：停用、非同專家專案、非頂層可派工成員、不在送件者範圍（`ClusterSource.SenderScope`）、正在停止都照 Rust 拒絕；啟動走 `MemberStarter`（`start.Service.StartBot`），脫離請求 context，等就緒上限 25 秒（內部 60 秒、每 200ms 查），就緒後再過一次 relay 政策。啟動失敗的 member_start_failed 訊息照 Rust `format!("{:?}", LcError)`（`lcdebug.go` 渲染 derive(Debug) 與 serde_json Value 的 Debug）；Go 端非 LcError 的錯誤以 `Upstream("…")` 呈現。
- API bot 額度上限與啟動失敗字串（`internal/apibot/apicap`，對照 `daemon/src/claude_api_cap.rs` 與 prompt_bot 的 api_native_start 段，#2542）：claude／openai 各自的 total cap（`LimitsSource` 提供設定），超過回 `api_total_cap_reached:cap=…:spent=…`；`Starts` 包 `start.APIBots.NativeStart`（Resume、不強制）並轉成 `start_failed:…`。不打對外 HTTP。
- `POST /api/bots/{id}/prompt` 的 bot／relay／expect_result 路徑（`api/core/messages_prompt_bot.go`，#2542）：存取改 UserAndBot（child 憑證仍轉 Rust）。照 prompt_bot 的順序：API bot 派工閘 → user_only 旗標 → request id → reply_quote（只限使用者）→ relay 認證（`relayauth`，relay_from 或 X-AM-Bot-Id）→ relay 政策 → expect_result（`expectreq` 建請求、群集 ClaimTarget／MemberIdle、附件、自動啟動、API bot 額度與 native start／prompt、投遞失敗分永久／暫時）或一般 relay（`Interceptor` 攔給 AGM、附件、自動啟動、lifecycle）。新依賴收在 `BotPromptPorts`（內嵌進 Runtime）：`Starter`、`Claims`（群集 `MemberIdle`／`ClaimTarget`，`expertcluster.Deps` 即滿足）、`Intercept`、`Requests *expectreq.Store`（鎖要和 relay runner 共用同一個 `relay.Locks`）、`APICap`、`APIStart`、`APIPrompt`。全部選填、`Configure` 不強制。bot 憑證的請求在讀 body 之前先查 `botPromptGap`：缺任一（含 `Policy`／`Cluster`）或任一 port 的 `RouteGap` 有缺，就整條原樣轉 Rust 並記一行 log，不寫 DB、不佔 permit、不送鍵；使用者的 prompt（含帶 `relay_from` 的拒絕）不查這一關、不受影響。接線在 `wire_api_botprompt.go`：`Starter`＝`c.lcRun.start`，它的 `RouteGap` 就是 bot start／restart 用的 `apiBotStartGate`，送達端（`lcSend.send.Missing()`）、啟動 peers、launcher 有一項沒接齊都算缺，目標是 API bot 時也一樣；`Claims`＝`c.api.relay.cluster`；`Intercept`＝`responder.Intercept`＋`c.store`／`c.apiEmit`；`Requests` 的鎖是 `c.run.relayLocks`；`APICap`／`APIStart`／`APIPrompt`＝`c.apibot` 的 `apiCap`／`apiStart`／`apiPrompt`。
- relay 政策（`internal/relaypolicy`，對照 `daemon/src/relay_policy.rs`）：實作 `runners/relay.Policy`（PromptAllowed／PromptBasis），三種 Admission、分享助理、manager_use 停用、AGM 角色、專家跨專案、role_not_applied、specialist／deputy 依據與提示字串都照 Rust；`Deputy` 介面由 `runners/relay.Deps`（RedirectedOpen／Acting）提供。另匯出 `APIBotConsultable`、`SpecialistDispatchAllows`、`MemberDisabledBody`。
- `POST /relay/kids`（`relay_kids.go`＋`internal/kidscache`，對照 `api.rs` 的 `relay_kids` 與 `kids_cache.rs`）：herdr shim 在 `agent list` 後取子 agent 的 prompt cache 狀態，回純文字（`text/plain; charset=utf-8`）。與 hook 一樣不走 auth middleware，靠 form 的 `bot_id`＋`X-AM-Bot-Token` 自證：讀 bot 失敗、不存在、已刪、token 空或不符一律 401 空字串；受限分享 bot（`IsCaged` 或讀失敗）403；列子 agent 失敗 503。不是 form（415）、缺或重複 `bot_id`（422）由 Go 回純文字。statusLine 的 API 活動時間由 `Runtime.Statuslines`（`cacheclock.Clock`）提供；未接時視為沒有 statusLine 紀錄，組裝 core 時要傳入同一個 Clock。
- 依賴（小介面，組裝端接）：`HookInbox`（`hookinbox.Inbox`）、`HookSink`（喚醒 hook worker、StatusLine 單槽處理 `spawn_statusline`，Go 尚無實作）、`Typist`（`prompt.Slash` 的 SendKeys／SendTextRecorded）、`DraftReader`（`composer_draft::snapshot`，Go 尚無實作）、`Stopper`／`Abandoner`（`stop.Service`，`AbandonTurn` 對照 `poller.rs` 的 `abandon_turn`）、`QueuedSender`（`core.QueuedNow` 轉接 `queue.Service.SendQueuedNow`，`queue.QueuedPane` 的正式實作 Go 尚無）、`Withdrawer`（`start.Service`，含 `WithdrawTurnBySender`）、`Prompter`（`prompt.Orchestrator`）、`StartingPrompter`（`prompt_starting_or_queue`，Go 尚無實作）、`DraftSubmitter`（`submit_composer_draft`，Go 尚無實作）。


## P3 supervisor 影子回放（P3-3g，#2506，`internal/supervisor/shadow_test.go`）

- 基準由 Rust 產生：`daemon/src/supervisor_tests/shadow_fixture.rs` 用真 `App`（flow_fixture）跑場景，把場景前後整個 DB dump 成 `INSERT OR REPLACE` 文字與每一步的呼叫和開始時間，寫進 `godaemon/internal/supervisor/testdata/shadow/<場景>.json`。只有設 `AGM_SUPERVISOR_SHADOW_OUT=<目錄>` 才寫檔；remote cargo 不轉送環境變數，重產時直接在本機執行建好的 `agents_managerd-*` 測試二進位（篩 `supervisor_tests::shadow_fixture`）。
- Go 端用 `schemaguard/fresh.sql`＋init 文字建影子 DB（`testdb.ShadowStore`），controller 的 `Now` 與 `db.SetNowFunc` 都設成該步的 Rust 開始時間，跑完用 `shadow.DiffDB`（`NormalizeNewULIDs`）比 init／Rust 終態／Go 終態。比對前把每格裡的 RFC3339 時間換成相對第一步的整數秒（`<T0+900s>`），吸收 Rust 實際耗時的毫秒差。
- 場景：撞限停放、時間到重送、409 保險絲與一般 defer、回合完成結算、通知放棄、核准改派。Go 的 port 替身照 Rust 真 port 在該場景的結果（沒有 run 的 bot 送字回 409「bot has no active run」、無額度讀數）。Rust 的 lifecycle 送字會先替目標 bot 建 conversation 列，這張表在會送字的場景不比，改斷言新增的 conversation 恰好是 Go 送過字的 bot。
- 尚未涵蓋：維護窗口（等 #2480 合併）、每台一次的額度回填（等 quota runners 接線）。
段二／三尚未接線：本機 `mark/unmark_share_keep`、bot 目錄私有檔寫入、identity env 查詢、claude 模型清單、portal `kick`，都經小介面接入，等對應單移植後接上。

### 段四：`Transport` 正式實作（#2531）

對照 Rust `HostConn::{ssh_exec_timeout, ssh_exec_stdin, ssh_stream}`（`crates/am-base/src/hosts.rs`）與 `SshStream`。測試對照：`reports/go-p3-2531-test-mapping.tsv`。

- `admin.SSHTransport{Port: *hostexec.Port}` 實作 `Transport`，接在 P3-0j 的 `hostexec` 上（同一套 SSH argv、`SSHTargetProblem`／`SSHOptsProblem` 驗證與程序群組 kill），不另寫 ssh 層。shadow／Replay 模式不建立它（W0 的 deny port 拒絕 `HostExecPort`）。
- `Exec`：沒有 stdin 資料時 script 經 stdin 送進 `/bin/sh -s`（Rust `ssh_exec_timeout`），有資料時 script 放 argv `/bin/sh -c`、資料走 stdin（`ssh_exec_stdin`）。`timeout` 經 `ports.WithExecBudget` 當這次呼叫的預算，不被 port 的 `DefaultTimeout` 截短；`timeout<=0` 用 30 秒（Rust `SSH_EXEC_TIMEOUT`）。輸出不設上限（Rust 無上限；會有大輸出的呼叫端走 `Stream` 自己限長）。非零退出回 `PortFailed`「`ssh <主機> failed (exit status: N): <stderr|no stderr>`」，ssh 本身失敗（255）回 `PortUnavailable`；呼叫端一律當 `ErrUnavailable`，與 Rust 相同。
- `Stream`（`hostexec.Port.Stream`，回 `*hostexec.Stream`）：script 放 argv `/bin/sh -c`，stdin 寫完就關（寫入失敗回錯並收掉行程，同 Rust）；stdout 直接是管線，不落地暫存檔；stderr 另收最多 64 KiB（Rust 管線接上不讀，遠端寫滿會卡住）。
  - 圍欄：送出前檢查 `Generation` 等於目前世代、主機未退役，否則 `PortConflict`／`PortNotFound`，不啟動 ssh。`local` 主機回 `PortInvalidInput`。
  - `Close`：殺掉整個程序群組、以讀取期限打斷進行中的 `Read`、關管線並回收；可重複呼叫。被打斷的 `Read` 回錯，不會看起來像正常結束，之後的 `Read` 回 `hostexec.ErrStreamClosed`。這是 5d 接線條件：`fencedBody.Read` 持有主機 authority gate，`Close` 打斷後 retire（重連／repoint）才拿得到寫鎖。
  - `ctx`：取消或到期同樣殺行程並讓 `Read` 回 `PortUnavailable`（`Cause` 為 `context.Canceled`／`DeadlineExceeded`）。`ctx` 管整條串流的生命週期（Rust 靠 drop），呼叫端要傳涵蓋整段下載的 ctx（請求 ctx），不能傳只涵蓋開啟階段的短 ctx。
  - 結束：stdout 讀到 EOF 回 `io.EOF`（同 Rust `Ok(0)`，長度由呼叫端比對）；遠端的退出碼與 stderr 由 `Close` 回報（Rust 不檢查）：255 回 `PortUnavailable`，其他非零回 `PortFailed`；由 `Close`／ctx 主動殺掉的不算失敗。
- 已知差異：Rust `ssh_exec` 忽略 script 寫入失敗，Go 在退出碼 0 但 stdin 沒寫完時回錯（`hostexec` 既有行為）；`sh -s` 正常會讀完 script，實際不會出現。

## P3 專家群集與派工標題（#2532，`internal/relay/expertcluster`、`internal/relay/relaytitle`）

- `relaytitle.Title` 對應 `relay_title::title`：純函式，逐句（`。`／換行）跳過「你是…」與含完成字眼的句子，絕對路徑只留檔名，第一個 `#編號` 移到最前，80 字元（rune）截斷。
- `expertcluster` 對應 `expert_cluster.rs`：純邏輯（`Group` 命名與撞名後綴、`PickBestMember`（track → menu 位置 → context（缺值當 50）→ 最近閒下來 → id）、`PickToStartMember`、`TierOf`、`ParseAutoTarget`、`ClusterKey`）與 DB 部分（`ProjectExecutors`、`SenderScope`、`DispatchableExecutors`、`MemberIdle`、`StartOneIfNeeded`、`ClaimTarget`）。`*Deps` 滿足 `runners/relay.ClusterClaimer`。
- 依賴是小介面：`QuotaReader`（`quota.Store` 的 `Get`）、`quota.Identities`、`FiveHourRules`（`NoFiveHour(key)`，對應 `am_base::quota::no_five_hour`，含 `no_five_hour` 設定與方案 Ultra 規則）、`MenuOrder`（config 的 `[[projects]].bots` 索引）、`DeputyProbe`（`runners/relay.Deps.Acting`）、`Starter`（`lifecycle::start_bot`）。Store／Quotas／Identities／FiveHour／Deputy 缺一律回錯；Starter 缺只記 warn。
- 自動啟動照 Rust 脫離呼叫端執行（goroutine＋`context.WithoutCancel`）。
- 接線待辦：resolve 路由（`resolve_cluster_target`／`resolve_auto_target`）與 prompt 路徑的 `cluster_key` 寫入在 api 層（#2502）。`no_five_hour`／`plan_label`／Ultra 判定已在 `internal/quota`（見下方 P3 地基 A 組，#2551／#2500），`FiveHourRules` 的正式實作即 `quota.Store.NoFiveHour`。

## 送達領域的接線（go-p3 W1B，#2519，`internal/lifecycle/sendwire`）

- `sendwire.Build(Env)` 一次建好送達領域的服務並互相接上：`prompt`（Prompts／Guards／ResumeMenu／Nudger／Slash／Steerer／BusySender／Orchestrator／LiveApplyWindows）、`queue`（Service＋SendNow）、`delivery.Services`、`owed`、`agyinsert`、`composerdraft`。`lateproof.Service` 與 `keepwarm` 不在這裡建，由 `Env.Late`、`Env.KeepWarm` 收回合領域的那一顆（`c.lcTurn.shared()`）。`Env` 必填 `RT`（呼叫當下才讀欄位，別的領域晚接也看得到）、`Store`（shadow DB）、`BootID`、`Events`、`Holds`（與 stop／restart 同一顆 `intents.Holds`）、`Late`、`KeepWarm`；這七項與 `RT` 的 Clock／BotLock／BgTasks／LocalFS／DBContext／RuntimeMeta 是 nil 或具型別 nil 都在建任何服務前拒絕，所以後面各 `New` 的缺依賴錯誤分支實際走不到。各服務拿到的 pane client 一律經 `Wiring.own` 核對是本 wiring 建的；別的 wiring 的 client 在 21 個入口都在碰 Herdr 前被拒（錯誤入口回「not built by this send wiring」、判斷式入口回保守值：target 已過期、guard 回 `host_changed`、send-now 回 `host_unreadable`／`LandedUnknown`、DraftPane 回只會報錯的 pane）。
- pane 存取統一是 `paneClient`（`RT.HerdrPort`＋`HostFence`＋session），同時滿足 prompt／delivery／composerdraft／agyinsert／lateproof 的 pane 介面；拿 client 之前先過 `RefuseHandedOff`（SQL 逐字守門 `handoff.rs`）、fence 與 session 連線的前後兩次檢查（同 Rust `client_for_run`）。收到 client 的每個入口用 `Wiring.own` 核對它是這一套 wiring 建的，別套 wiring 的 client 一律回「尚未接上」、不碰任何 pane。
- 別的領域的協作者由 `Env.Ext()` 在呼叫當下取得（stop、messages、agybusy、observed 與一組函式掛點）。沒接的掛點一律走保守路徑：會送字或改狀態的回 `LcUpstream`「尚未接上」，閘門類視為仍在等（agy busy 視為佔用、額度是否已解除視為未解除；佇列 flush 看到缺 `ResumeGate` 也當成仍在等），從不回報成功。prompt 送出（`innerLocked`）與 `submit_draft` 一進鎖就先核對掛點（`ResumeGate.Wired`；會走打斷寬限的可排隊 relay 再核對 `Grace.Wired`＝stop），缺就回「尚未接上」，早於任何 DB 寫入（含建 conversation、已有 in_flight 時的排隊分支）。鎖內入口 `PromptExpectRunLocked`／`CompactLocked` 要求 guard 仍持有、且是目標 bot 的鎖，否則回 `LcUpstream`、不送鍵。`Wiring.Missing()` 列出還沒接的掛點。
- `delivery.Services.Guard` 接 `Guards.FinalAgentPromptGuard`，是送字前最後一道。`Wiring.RecoverSteps()`：30 `recover_live_apply_debts`、115 `queue rearm_retries`。沒有背景迴圈：`codex-live` 是每個 run 一次的背景工作（見 #2545 一節）。
- keep-warm、late proof、`c.rt.TurnControl`、`c.rt.TurnClose` 都歸 lifecycle_turn。keep-warm 用鎖內版本 `Orchestrator.PromptExpectRunLocked`、`Slash.CompactLocked`（呼叫端已握 bot 鎖，不重入）。
- `cmd/agents-managerd-go/wire_lifecycle_send.go`：`c.lcSend.send`（`*sendwire.Wiring`）、`c.lcSend.peers`（`sendwire.Ext`，呼叫當下才讀）。`wire_lifecycle_send_peers.go` 指派 `peers` 裡 core 已有實例的掛點（`bindSendPeers`）、回合端的 `c.lcTurn.in` 與 `c.events.in.Nudge`／`Queue`（`bindTurnInputs`）。還沒接的掛點與等誰列在同檔 `pendingSendPeers`，`c.lcSend.gaps()` 逐項帶出；接上的人刪掉那一列。
- `wire_lifecycle_sendrest.go`（`bindSendRest`）接送達端其餘的實作：`ResumeGate`＝`internal/lifecycle/resumegate`（對照 `resume_gate.rs`：claude 帶 hook 的 resume 在驗證前等 120 秒、blocked 或剛解除再給 60 秒，過期 CAS 寫 `unverified`＋系統訊息後放行；寫不進去照樣放行、記 warn）；`Attachments`／`AttachTx` 包 `runwire.StartingSends`（以 bot 的專案限定、`state='ready'`）；`AgyDialog`＝`agyscreen.BlockingDialog`；`CodexNotices`＝`codexnotice.Service`（安全橫幅通知與 ops_alert；額度提示的延後擷取與草稿、暫停巡邏在 `wire_events_inputs.go`）。
- 掛點裡要注意的：`CollectHooks` 的呼叫端（agy 插入）已持 bot 鎖，實作不再取鎖；`UnwatchRunPane` 查不到 run 的 session 就留著 watcher、記 warn，`events.Registry.Unwatch` 取消後不等 watcher 結束並一併清掉那個 pane 的序號與鎖（同 Rust `unwatch_pane_on_session`；呼叫端可能持 bot 鎖）；`AgyLastWrite` 任何一步不知道都回「不知道」；`OwnsBot` 讀不到就回錯；`Quota.LimitClearedSince` 讀不到視為未解除；`APINativePrompt` 走 `apibotrt.Prompter`，commit 後由 `c.apibot.prod` 起背景回合，shadow 的 HTTP 一律拒絕。
- 對照表 `reports/go-p3-2519-test-mapping.tsv`。

## P3 接線 W2：runners（#2521，`internal/runners/runwire`、`cmd/agents-managerd-go/wire_runners.go`）

- `runwire` 只做轉接：把 runners 各消費端宣告的小介面接到既有正式實作，依賴以消費端小介面收（`Authority`＝`*hostauth.Manager`、`HostSessions`、`ToolsView`、`SpawnHerdrPort`＝`ports.HerdrPort` 的子集、webpush 的幾個方法），不自己建任何 port。
- 已有的 adapter：`QuotaAccess`（`ports.QuotaAccess`，對應 Rust `AppQuotaAccess`）、`QuotaHosts`、`HostState`／`PassHosts`／`PaneHosts`／`HostNames`、`IntentStore`／`RestartHold`、`SpawnHints`、`SpawnHosts`（relay 的 `SpawnHosts`／`SpawnFence`／`SpawnHerdr`／`HerdrAgents`）、`Tools`（`KickTools`、`ToolLookup`、relay 的身份清單）、`KindPrefs`、`KickNotify`、`LoginExpiryPush`。
- `SpawnFence.RunCurrent` 的回呼內只用 `IsCurrentNow`（查旗標、不取 authority gate）；回呼內再呼叫 `RunCurrent` 會在有 writer 排隊時死鎖，禁止。
- `QuotaAccess.NoFiveHour` 由接線注入 `quota.Store.NoFiveHour`（`[quota.claude]` 的 `no_five_hour`／`plan_label`、Ultra 方案，#2551／#2500 已移植）。
- `wire_runners.go` 目前只建不依賴其他領域的單一實例：`c.run.intents`（`FailureInbox` 已接）、`intentStore`、`restartHold`（共用 `c.holds`）、`kindPrefs`、`modelsCache`、`promptCache`、`relayLocks`、`spawnGate`、`quotaCache`（shadow 寫池）。其他領域要用就讀 `c.run.<欄位>`，不要另建。
- W6 晚綁：`runnersPeersOf(c)` 回傳 W6／webpush／judge 要給的依賴（`quotaIDs`、`quotaHosts`、`quotaPush`、`judgeNoter`），目前全空。`quotaIDs` 與 `quotaHosts` 都到齊才建唯一的 `c.run.quotaStore`（shadow 根目錄、寫 `c.run.quotaCache`）並登錄 W2 迴圈 `reset-credit-expiry`（`RunCreditExpiryTicker` 讀 `quotaStore.Readings`、寫 shadow 的 `supervisor_inbox`）；未到齊時 `quotaStore` 為 nil（`allowedNil` 登記）、W2 迴圈 0 個。quota 事件（`emit`）等 W8 sink，現在不發。
- 消費端晚綁入口：`c.run.quota`（`ports.QuotaAccess`，呼叫當下轉給 `c.rt.QuotaAccess`）與 `c.run.limits`（W1E 的 `TurnCloseClearLimit`、W1C 的 `ClearLimitHitOlderThan`，每次呼叫才讀當下的 `c.run.quotaStore` 與 `c.run.peers`，建 core 後補接也生效）。依賴未接時一律回 `PortUnavailable`，不 panic、不當成功；`runwire.QuotaAccess` 缺 `Store`／`Ids`／`Push`／`Cleared`／`NoFiveHour` 時同樣回 `PortUnavailable`，且不先動到 store。
- 影子邊界的測試（`wire_runners_test.go` 的 `watchedShadowCore`）在建 core 之前就開始觀測：`http.DefaultTransport` 換成拒絕並計數的 transport、live DB 逐表逐列快照、live 資料目錄快照；收尾另查 `denyPort` 次數與 `ReplayHerdr.Intents()`。直接自建 `http.Transport` 連線的程式觀測不到。
- 其餘 runners 介面與 W2 的背景迴圈卡在別張接線單（W6 的 hostauth／tools／config、W8 的 sink、W1 各段的 lifecycle 服務、W3、W4）或 Go 尚未移植的邏輯；逐項狀態在 `reports/go-p3-2521-test-mapping.tsv`（note 欄 `blocked <單>`／`gap`）。
## P3 地基 A 組（#2551）：claude 沒有 5 小時窗（#2500）

- `[quota.claude]` 的 `no_five_hour`、`plan_label` 由 `config.QuotaCfg` 解析，`Reader.QuotaFresh` 熱重載（對應 Rust `quota_fresh`）。
- 規則存在 `quota.Store` 上（Rust 是行程全域）：`SetClaudeQuotaRules`、`NoFiveHour`、`IgnoresHit`、`ClaudePlanOverride`、`SweepNoFiveHour`。`setInner`、`LoadCache`、`SeedLimitHit`、`RestoreLimitHit` 套用的位置與 Rust 相同；`setInner` 也照 Rust 沿用上一份的 `plan`。
- `runners/quota.SyncNoFiveHour` 對應 `sync_no_five_hour`（啟動步驟 50 與 claude poller 每輪）；`PickLimitHit` 多一個 `ignores` 參數對應 `ignores_hit`。
- `state::emit_host_changed` 對應 `internal/hostwire` 的 `HostChanges.Publish`：在 `RunIfCurrent` 閘內依序推 `host_changed`、`daemon_status`、該主機每顆 live bot 的 `bot_status`；舊 fence 什麼都不推。`tools.Cache.Snapshot` 是唯讀複本。
- grok 額度輪詢：`quota.ParseGrokUsage`／`ParseGrokReset`（DST 缺口與重疊照 chrono `earliest()`）、`internal/probews`（#2552b 的 `Registry`：key 與 Rust 同為 `(herdr socket 路徑, workspace)`，`probe-workspaces.json` 的欄位也相同，Rust 留下的檔重啟後讀得回來；`probews.Sessions` 把 `(host, session)` 經接線給的 `SocketOf` 換成 socket，`IsProbeWorkspace`＝`is_probe`（執行中與結束後 30 秒，給 agent 事件抑制）、`IsOursWorkspace`＝`is_ours`（另含未確認關掉的殘留，給 pane 掃描））、`runners/quota.GrokDeps`（`RefreshGrok`／`RefreshGrokIfDue`／`Run`，30 秒一輪；herdr 經窄介面 `ProbeHerdr`，`ProbeClient.Socket` 是登記用的 socket 路徑；組裝端的 `grokProbeClient`（`internal/runners/quota/herdrgrok.go`）把同一個 `HerdrProbeClients` 借到的 pane 轉成 `ProbeHerdr`；探測 workspace 在每條結束路徑都關掉，關完才解除登記）。`Backoff`、`HostProbeLocks` 是 claude／agy 共用的退避表與每台主機探測鎖。
- claude 額度輪詢：`quota.ParseClaudeUsageReport`（`stream-json` 的 `usage_report`，看 `kind` 分桶）與 `ParseClaudeUsage`（純文字／對話框版面）、`ParseClaudeReset`（括號裡的 IANA 時區認不出就回不知道，`time/tzdata` 內嵌）、`SplitClaudeProbeOutput`；`runners/quota.RunMarkedPane`（#2552b 的實作，claude／agy 共用的「開 workspace、打指令、等標記」：經 `ProbePane`＝`HerdrProbePane` 走 `ports.HerdrPort`，shadow 下只記意圖；結束路徑一律關 workspace、先收登記過的殘留；begin 標記出現後不再重打指令）、`PlanClaudeTargets`／`ForcedClaudeTarget`、`ClaudeProbeState`（失敗退避與 `/usage` 讀到時刻，只在記憶體）、`ClaudeDeps.RefreshClaude`／`ForceProbe`／`Run`（60 秒一輪，每輪先 `SyncNoFiveHour`）。身份登入寫回 tools 快取（`Record`）、探測用的 `ProbePane`（`Client`，接 `HerdrProbeClients.ClientForFence`；socket 路徑由 `ProbeSockets` 解析，沒接解析器或解析不到就在建立探測 session 前回錯、不開探測）、共用主機 label 標記（`Label`）都由組裝端注入。
- codex 額度輪詢：`runners/quota.CodexDeps`（`RefreshCodex` 問 app-server `account/rateLimits/read`，有自己 `CODEX_HOME` 的身份各問一次；`RefreshFromPanes` 讀執行中 codex pane 的狀態列，`PaneWindowUsed` 決定採不採用；`Run` 每 60 秒讀 pane、每 300 秒問 app-server）。RPC 走 `runaux.Models.CodexRPC`／`IdentityHome`。
- agy 額度輪詢：解析、探測指令與失敗分類只有一份，在 #2552b 的 `internal/quotaagy`（`ParseUsage`／`ReadUsage`／`ReadLocalRun`／`ProbeErrors`）與 `runners/quota.AgyProbes`（本機跑拋棄式目錄的腳本，遠端在 herdr pane 裡跑）。本單的 `runners/quota.AgyDeps` 只做輪詢與回寫：`RefreshAgy`／`RefreshIfDue`／`RefreshIdentities`／`OnIdentityLoggedIn`／`RecordProbeResult` 與 60 秒的 `Run`，探測一律呼叫 `Probes.IdentityProbe`（預設帳號傳空身份）；失敗冷卻與授權冷卻 `FencedCooldowns` 綁主機世代，寫旗標與冷卻包在 `RunIfCurrent` 裡；`quotaagy.ProbeErrors` 合進 tools JSON 的 `quota_error`。登入 watcher 與身份重驗用 #2552b 的 `AgyLoginWatcher`／`AgyIdentityPoller`，`AgyLoginRefresh{Deps}` 是它們要的 `AgyRefresh`／`AgyToolState`。logout 尚未移植。
- pane 掃描／GC／未認領通知（`runners/reconcile.PaneScan`，`panescan.go`）＝`daemon/src/panes.rs` 的 `scan_snapshot`／`scan_host`／`record_scan_gone`／`rescan`／`spawn_scanner`／`note_purpose`／`gc_host`／`notify_unowned_and_orphans`：`ScanPanesSnapshot`、`GCPanes`、`NotifyUnownedAndOrphans` 的簽名就是 `reconcile.PaneSurvey` 的那三個方法；`NotePurpose` 給 relay 的 `SpawnSupport.NotePurpose`；`Run(ctx)` 是 `pane-scanner` 迴圈（先睡 60 秒、只掃連得上的主機）。建在同一顆 `*reconcile.Panes` 上（共用 `PaneProbe`、`PaneSideEffects`、`closeAndConfirm`），其餘依賴走注入：`Footprint`（`handoff::footprint`）、`Owned`（shared host 的 `pane_host_ownership`）、`IsOurs`（`probews.Sessions.IsOursWorkspace`，帶掃描用的 session；對應 Rust `probe_ws::is_ours`，未關的探測殘留也排除）、`Inbox`（`StoreInbox`＝`supervisorinbox.PushInbox`）、`Settings`（`[panes]` 的 `idle_close_secs`／`scratch_name`／`close_log_lines`；`AM_PANE_IDLE_CLOSE_SECS` 與下限的解析由接線端做）。
  - 與 Rust 的差異：`record_scan` 的讀寫包在一個寫入交易裡（Rust 逐句打 pool），中途失敗整輪不落地；保留中的 scratch（`RESERVED_SCRATCH`）與掃描互斥鎖記在 `PaneScan` 實例上（Rust 是行程全域），組裝層只建一顆；GC 關閉前的畫面尾巴只記行數、用途回報只記有沒有帶用途（不把 pane 內容寫進 log）；`panes_changed` 的指紋去重與清草稿在 `PaneSideEffects`（#2509）。
  - `ports.HerdrPaneInfo` 補 `ForegroundCwd`（`foreground_cwd`），relay 子 agent pretrust 取 cwd 用。
- child 退役（`runners/reconcile.ChildRetire`，`childretire.go`）＝`daemon/src/child_retire.rs`＋`am-base::child_reconcile_safety`：`RetireChild`／`RetirementBlock`／`HerdrMaintenanceActive` 就是 `reconcile.ChildRetirement`；`RetireExplicitly` 給 promote（#2513 的 `RetireChild(ctx, id, why) (retired, err)` 形狀）；`Retire` 是不帶 `AfterRetired` 的核心。隱式退役依序擋：專案已移交、分享用 bot（讀不到也算）、AGM 的 child（推 `child_retire_refused`，去重鍵錨在一小時內的上一則）；寫入交易內重查移交與 hold／grace，退役紀錄（`intents` 的 `retire_child`／`done`）先寫、軟刪同一句帶「沒有執行中的 run」條件，任何一步不成立整筆回滾。`RetirementBlockOn`／`RecordRetirementGraceOn` 給復原路徑在自己的交易裡用。
  - 依賴走注入：`Owned`（`supervisor_owned::load`，Go 在 #2545 的 `supervisorowned`）、`Routes`（`ports.HostRuntime` 的 `SessionForRun`／`CurrentFence`）、`Herdr.PaneGet`、`Maintenance`、`Drafts.ClearKeys`（#2509）、`AfterRetired`（`schedule_retention_after_delete`）、`BootID`、`Clock`、`Log`。
  - 與 Rust 的差異：`call_site` 是 `runtime.Caller` 的 `godaemon/…/file.go:line`（沒有欄號；`#[track_caller]` 改成入口方法各自取呼叫端）；`race_point` 改成套件內的測試鉤。
- 子 agent 帳號偵測（`runners/paneidentity`）＝`am-base::pane_identity`＋`daemon/src/runners/pane_identity.rs`：`Service.SyncChildIdentity`／`ProbeDue`／`ResetProbe` 是 `reconcile.ChildModels` 的那三個方法；純函式 `PsCmd`／`ParsePsEnv`／`NormDir`／`IdentityNamed`／`ChildIdentity`；探測表 `Probes`（`Due`／`Begin`／`Mark`／`Release`／`Reset`／`ResetHost`／`RetainBots`）是實例而非行程全域，組裝層只有 `c.hosts.paneProbes` 一顆：對帳、`host_changed`（發事件前）與主機重設共用；bot 清理時由 `RetainBotState` 呼叫 `RetainBots`。`PsProcEnv` 走 `ports.HostExecPort`（本機與 ssh 同一條路）。
  - 等待 identity admission、寫 run、寫 bot 都在 `Hosts.RunIfCurrent`（`hostauth.Manager.RunIfCurrent`，對應 Rust `fence.run_current`）裡：主機換代要等這段寫完，換代後才到的舊探測什麼都不寫、探測維持未完成。
  - 與 Rust 的差異：log 不記帳號目錄，只記有沒有帶。
- `relay.StoreRoles`（`spawnroles.go`）＝`expert_peers::spawn_authority` 給 `relay.SpawnRoles` 的 store 實作：bot／專案不存在或已刪 → 無 reason 的 forbidden；child（有 parent 或 `managed_by='child'`）→ `child_cannot_spawn`；expert 專案 → `expert_no_child`；讀取失敗回一般錯誤（不是 `*SpawnDenied`），`roleAllows` 一律當不允許。HTTP 端點在 `api/c4`。
- 本單不重做、由別的分支提供的項目：delete／promote intent 恢復（#2513）、pretrust（#2545）、`read_marks::covers`（#2552b）、`reconcile_host`（已在 main，#2486）。

### lifecycle run 接線（go-p3 W1A，#2518，`internal/lifecycle/runwire`＋`cmd/agents-managerd-go/wire_lifecycle_run.go`）

- 範圍：start、stop（含 `Purger`）、setup、lcaux。poller／stuckturns／messages／live／judge／spoolreplay 歸 W1D，hookproc／transcript／observed 歸 W1C。
- `runwire.Base` 放共用相依（`*ports.RuntimeSet`、shadow `CoreStore`、`intents.Holds`／`Store`、`Authority`）；`Peers` 是別領域服務的延遲繫結（func 欄位，nil＝未接線）。adapter 一律 `struct{ B *Base }`，呼叫時才取 peer 與 ports。
- `runwire.Build(base, opts)` 只建構，不起 goroutine、不連外、不寫 DB。`Run.Loops()`／`Run.Recover()` 由 `wireLifecycleRun` 登記進 `c.loops`／`c.recover`：迴圈 `bot-trash-gc`、`agy-images-collect`、`attach-sweep`、復原步驟 140 `purge_deleted_bot_dirs`。
- 還沒到位的東西一律不回成功：peer 未接線回 `ErrNotWired`（`PortUnavailable` 的 `PortError`，可按型別判斷）、Go 尚未移植回 `ErrNotPorted`（沒移植的遠端 kill guard 腳本是 `exit 2`）、`RuntimeSet` 尚未接上的 `HostRuntime`／`Transcripts`／`ConfigReader`／`EventSink` 與 hostauth 回 `PortUnavailable`、`Maintenance` 未接時拒收新工作。
- `wireLifecycleRun` 另外指派 `c.rt.CaptureParser`（`capture/claude`），並接上 W8 的 `c.events.in.ChildAlerts`（`runChildAlerts`）、`Exits`（`runExits`）、`DefaultConnected`（`run.SetDefaultConnected`）、`SyncDefault`（`run.SyncDefault`）。`Exits.MarkRunExited` 回傳 queue 的真實結果：只有 `ExitNotRecorded`（含 queue 未接線）回報沒記錄，W8 的 pane-close 據此重試。`wireLifecycleSend` 建好 send 後把 `c.lcRun.peers` 的 `Queue`／`Prompt`／`Prompts`／`Nudger` 指到同一組 send 服務，並把 `c.lcSend.peers.Stop`／`StartBot` 指到 run 的 stop／start。`wireAPIBot` 晚綁 `c.apibot.peers.Stop`（`c.lcRun.stop`）、`AgentMD`（`setup.Deps.LoadAgentMD(…, nil)`，同 Rust `agent_md::load(app, &project, None)`；`ConfigReader` 未接回 `PortUnavailable`、`AgentsFresh` 失敗原樣回錯，不以預設時區假成功），並把 `c.lcRun.peers.StopAPIBots` 指到 `c.apibot.stop`。`c.lcRun.auth` 指到 `c.hosts.auth`（同一顆 `hostauth.Manager`）；其他領域的服務填進 `c.lcRun.peers`。尚缺的項目與負責單列在 `runGaps`。
- 子 agent 原 pane 重啟（`RestartChildInPane`）在開始改動（記 grace）後改用 `context.WithoutCancel`：呼叫端取消不會中斷 Ctrl+C、等退出、`BackToRunning` 或新 run 的 `agent.start` 重試，照 Rust 一路收尾。
- Launcher（#2490）：`wireLifecycleRun` 指派 `peers.StartLauncher`，來源放在 `c.lcRun.launcher`（`runwire.LauncherSources`），分享的 `PrepareDeps`、模型快取在呼叫當下才讀。啟動覆寫在 `internal/runtimeoverlay`（Rust `runtime_overlay.rs`）：`For` 讀專案或分享狀態失敗就回錯；`PolicyRevNow` 給 `/api/state` 用，尚未接到 `stateview.Sources`。
  - 比 Rust 嚴：指定的身份在該主機查不到、身份設定讀不到、受限 bot 的 HOME 或遠端站台取不到，一律拒絕啟動（Rust 分別是不帶身份環境變數、以空 HOME 進籠子）。`PaneEnv` 用呼叫端的 fence，主機換代就拒絕。
  - shadow 模式不在 shadow 目錄外建分享收件匣；persona、shim、受限提示都經 `RuntimeSet.LocalFS`。
  - `StartupDigest` 未接時不帶摘要並記 warn。模型清單沒有 codex app-server spawner（本機）與遠端 agy pane 探測：前者回錯或用上次清單，後者用上次清單或靜態清單。`Options.InterruptHook` 看該主機已安裝的 claude 版本（`c.hostUp.watch`），版本不明時不裝。
- 啟動與重啟的其餘依賴（#2490）：`wire_lifecycle_run_start.go` 的 `wireLifecycleRunStart` 一次指派 `peers.Start*`（`StartLauncher` 在 `wireLifecycleRun`、`StartAPIBots` 在 `wireAPIBotStart`）與 `MainSession`，實作在 `runwire/startdeps_*.go`；別領域的實例在呼叫當下才讀 `core`。
  - `StartHerdr`＝`Base.HerdrAt`：只在 fence 現行、session 屬於該主機時給 client，每次呼叫帶著那個 fence；`start` 在 `RunIfCurrent` 裡用 `ContextBound.Within` 換成持有 gate 的 ctx，不重複取 gate。client 的呼叫不跟著請求取消。
  - `ChildOps.ClientForRun` 取 client 前後各驗一次 bot 的主機與 fence，換代回 `host_changed`。子 agent 的退休寬限與撞名保留由 `reconcile.ChildSafety` 寫，SQL 與讀取端同在 `childretire.go`。
  - 換身份搬 claude 對話檔在 `internal/transcriptstage`：來源與目的地逐層 `O_NOFOLLOW` 開啟，先寫暫存再以不覆寫的改名就位；目的地已有較長且前綴相同的檔就沿用，內容分歧時舊檔改名保留；失敗回 `transcript_missing`，改開新對話。目的地要先過 `Allow`，非 live 模式只放行 shadow 目錄內（先解 symlink），`rewind.AnchorEnsure` 用同一道檢查。
  - 預先信任工作目錄在 `internal/trust`（Rust `trust.rs`）：本機經 `RuntimeSet.LocalFS`，遠端在 `RunIfCurrent` 內以校驗碼比對後寫入，整段最多 8 秒；失敗只帶警告，留給 CLI 的信任對話框。
  - CLI 安裝預檢照 Rust：明確找不到就拒絕，探測本身跑不起來記 warn 後續行。
  - `c.lcRun.captureHookless`（無 hook 的 adopted pane 擷取）與 `c.events.in.ExternalTurns` 由 `lifecycle_poll` 指派；具名的待接輸入：`peers.ScheduleCodexNoticeCapture`；未接時分別記 warn 或回 `ErrNotWired`。
  - 具名的待接輸入：`c.lcRun.captureHookless`（無 hook 的 adopted pane 擷取）、`c.events.in.ExternalTurns`；未接時分別記 warn 或回 `ErrNotWired`。
- 啟停入口（`wire_api_botstart.go`，`POST /api/bots/{id}/start`、`/restart`）：`apiBotStarts` 實作 `apicore.BotLifecycle`，同檔指派 `peers.StartAPIBots`（`c.apibot.native`，與 `APINativeStart` 同一顆）與 `c.lcSend.peers.IdleWakeLocked`（呼叫端已持 bot 鎖，不再取鎖；脫離請求生命週期）。
  - `apiBotStartGate` 每次請求都查：送達的 `Ext` 全齊、`schedulesStartPeers`、hostauth、Launcher、bot_status 投影、supervisor、API bot runtime。缺任何一項，這兩條路由整條轉 Rust，不會只用 Go 做一半；目前還缺 `peers.WatchPane`，所以仍由 Rust 處理，接齊後自動改由 Go 服務。
  - 重啟合併用全 core 一顆 `restartcoalesce.Table`。領頭的失敗或 panic 都會放開等待者；等待者的請求取消就離開，不會接手成為領頭去重啟。
- start 與 stop 共用 core 的同一顆 `intents.Holds`；主機 fence 一律來自 hostauth，換代後舊 fence 的 `RunIfCurrent`／`ExecIfCurrent` 不執行。
- 對照表：`reports/go-p3-2518-test-mapping.tsv`。

### agy 產圖收集（#2549，`internal/lifecycle/agyimages`＋`wire_lifecycle_agyimages.go`）

- 全 core 一顆 `agyimages.Service`：`Begin` 指到 `c.lcSend.peers.AgyImagesBegin`（提示送出、排隊與啟動中收件共用），`Loop` 指到 `c.lcRun.peers.AgyImagesLoop`，即 `agy-images-collect` 迴圈（restartable）。同一個迴圈每 5 秒收到期的標記、每 300 秒清一次過期與超量的圖；清理與收集不會同時跑。
- 只收回合開始時快照裡沒有、而且這顆 bot 沒收過（`agy_images` 雜湊）的圖；快照讀不到的回合標成 `skipped`，不猜。
- 圖檔先以原子寫入就位在 `<data-dir>/attachments/<bot>/agy-<sha256>.<ext>`（與遠端主機的上傳附件同一個目錄），再用一個寫入交易寫訊息、附件、`agy_images` 與標記。交易失敗就刪掉剛寫的檔、標記照退避重試；Rust 是先提交再改名，改名失敗會留下指向不存在檔案的附件。
- 本機讀圖經 `os.Root`，逃出對話目錄的 symlink 與最後一層的 symlink 都不讀。
- 非 live 模式不讀使用者家目錄、不連遠端、不刪 shadow 目錄外的檔：本機與遠端的快照都拿不到，新回合標成 `skipped`。

### blocked 原因、dangerous rm 與問卷巡邏（#2564 L7，`wire_lifecycle_prompts.go`）

- `wireLifecyclePrompts` 排在 `api_pending` 之後，單一實例放 `c.prompts`：`reasons`（`blockedreason.Tracker`）、`dangerous`／`dangerousWatch`（`dangerousrm`）、`survey`（`surveydismiss.Dismisser`）、`codexMigration`、`watcher`（`surveywatch.Watcher`）。codex 非同步提問沿用 `c.pending.codexAsync`，`blockedreason` 的提問原因就存在那一顆，不另存。
- 指派：`c.events.in` 的 `DangerousRm`、`DangerousBlock`、`Survey`、`CodexMigration`、`CodexQuestions`、`BlockedReasons`、`FalseBlocked`；`c.lcObs.peers.blocked`；`c.lcRun.peers` 的 `BlockedReason`、`SurveyLoop`；`c.lcSend.peers.DangerousRmNotify`；`c.misc.push` 的 `BlockedText`（先取待答題目，沒有才用 blocked 原因，同 Rust `blocked_line`）。`FalseBlocked` 與巡邏的選單觀察在呼叫當下取 `c.lcObs.hooks.runtime()` 的 `observed.Tracker`，沒接齊回 `errObsNotWired`。
- `survey-watcher`：60 秒一輪的選單觀察與 10 秒一輪的問卷巡邏，任一邊 panic 就一起收掉、由外層重啟。送鍵的只有問卷（`surveydismiss`）、Resume 選單（`prompt.ResumeMenu`）與 codex cwd 提示，影子模式只由 `ReplayHerdr` 記錄。問卷目標以主機 fence 的 generation 代替 Rust 的 `socket_path`，主機換代就不送。
- dangerous rm 的通知只記在行程記憶體，同一句警語＋同一個指令只講一次；daemon 重啟時框還開著會再講一次（同 Rust）。daemon 從不替使用者按。
- 巡邏的 Session paused 觀察走 `events.in.SessionPause` 的 `Observe(ctx, run)`（`runners/events.SessionPause`）。還沒接：`c.prompts.retainRuns` 等 `events.in.RetainRunState`；`messages.Service` 接上前，確認框的系統訊息只留 warn。

### W5 分享與預覽接線（#2524）

分享 portal、管理與 keep 使用同一個 shadow store、BotLocks 與 event bus。下載、附件、SVG 檢查與 SSH 串流沿用 share/portal、share/svgcheck 和 share/admin.SSHTransport。預覽服務登記步驟 180 reconcile_all 與 preview-watcher；preview-watcher 收尾時等在途的 watcher 結束。preview 群組的 ticket 路由依票真正需要的來源判斷：外部存取、隧道、預覽設定、主機 runtime（主機世代）、本機行程探測任一未接就回 503 `{"error":"unavailable","reason":"not_wired","what":…}`，不核發票（LAN 開關不影響票，與 Rust 相同）。

來源由 `shareLiveSources`／`previewLiveSources` 一次填好，呼叫當下才讀別領域的實例（#2564 M9）：

| 來源 | 實作 |
|---|---|
| 分享的主機世代、連線、`remote_path` | `c.hosts.auth`、`c.hosts.link`、`auth.Resolve` |
| instance | 組裝時由資料目錄算（`startup::instance_slug`：預設目錄＝無，其他＝路徑的 FNV-1a 64）並放在 `RuntimeMeta.Instance()`，全 core 讀同一個值；算不出來就讓啟動失敗（同 Rust）。`herdrupgrade` 也讀這個 |
| 分享設定、預覽設定 | `c.hosts.cfg.Get()` 的 `[share]`、`[preview]` |
| bot 連線、身分環境 | `c.hosts.sessions`、`c.hosts.identities` |
| 模型清單 | `lcRun.launcher.Models` |
| 送訊、SVG 提醒 | `lcRun.start`；先過 `apiPrompts.startingGate`，缺 peer 時回 not_wired |
| 額度通知 | 擁有者對話的系統訊息（24 小時一則）＋`share_storage_full` ops_alert；訊息那半要 `lcRun.peers.Messages` |
| 本機 keep 標記 | `admin.MarkLocalShareKeep`／`UnmarkLocalShareKeep`（fd 綁定，不跟符號連結） |
| 預覽外部存取、LAN 開關 | `c.hosts.external` |
| 預覽隧道 | `mgr.Tunnel` |
| 預覽本機行程探測 | Linux 讀 `/proc`，其他平台 `lsof`／`ps`；shadow 下一律拒絕 |

分享頁的靜態檔：`Deps.Embedded` 接 `webui.NewFiles(webui.FS()).Serve`，與主 UI 同一份嵌入檔（`internal/webui/dist`）。`/s/{token}` 送 `share.html`，沒嵌到就回佔位頁；`GET /assets/{path}` 只給 `assets/` 底下固定幾種副檔名，`..`、隱藏檔、其他路徑一律 404，沒有 SPA fallback，portal 拿不到 `index.html`。ETag／304 照 `am-base/src/assets.rs`；`Cache-Control` 由 portal 的 header 層決定：assets 200 才 immutable 一年，其餘（含 304 與 `share.html`）`no-store`。與 Rust 的差異：`go.mod` 沒有 brotli，只做 gzip。

- `internal/webui/dist` 要在編譯前手動從 `web/dist` 複製（見 `BUILD-CACHE.md`），沒有機制檢查新舊；漏複製時 portal 只有佔位頁、複製舊的就送舊頁。

建立分享 bot：`wire_share_creation.go` 的 `shareCreation{c}` 實作 `core.BotCreation` 的 `ReserveShareBot`／`FinishShareBot`／`KeepNewRemoteShare`，給 bots 領域的 `Runtime.Creation` 嵌入（`wire_api_creation.go` 的 `apiCreation` 已指派並嵌入）。非 live 時本機與遠端都在碰任何檔案前拒絕（503 not_wired，`what: share bot folder`），收尾與保留標記也不做。三個方法不跟著請求取消，免得斷線留下建到一半的資料夾。

本機建立失敗的回滾（`AdminDeps.RemoveAll`＝`shareRemoveAll`，收件匣失敗、寫 DB 失敗、`FinishShareBot` 的 `created=false` 三處）：非 live 只准刪 shadow 根目錄內。live 另外只准刪「這次新建的」那一個（`wire_share_rollback.go`）：建好就記下路徑與 inode，收尾或回滾後移除紀錄；刪之前上層要正好是目前的分享資料夾根目錄、同名項目還是同一個真目錄，再從根目錄的 fd（`os.Root`）刪，不跟符號連結。其他一律拒絕。刪不掉只記 warn（帶路徑），不改回給呼叫端的錯誤；紀錄只在記憶體，daemon 在建立途中結束、或途中改了 `folders_root`，資料夾會留著。遠端照舊只 `rmdir`。

還沒有來源的：

- `local.Prompt`：啟動時由 `runwire` 的 launcher 覆寫成 `installLocalPrompt`，`c.share.prepare` 沒有別的呼叫端，不需要來源。
- `lcRun.run.Base.Instance`（lifecycle run、codex stop-hook、remote trash）、`spoolreplay.Deps.Instance`、`hostloops.Deps.Instance` 都取 `RuntimeMeta.Instance()`；`RuntimeMeta.Isolated()` 等於有實例名。
- `extaccess.Deps.PreviewPort` 仍是預設埠，沒有讀 `[preview] proxy_port`（`wire_hosts.go`，host 領域）。

只有提供 listen 設定才啟動分享監聽；outbox keeper 在背景執行。`wireShare` 也呼叫 `wireShareBudget`，非 live 一律清掉遠端計量。

- 影子模式（runtime mode 不是 live）在組裝時就封住對外：share-portal-listener 換成不 bind 的版本（即使 listen 設定合法），預覽隧道的 Open 由 shadow 拒絕、Close 不呼叫來源，晚綁的隧道來源完全不會被呼叫。
- 正式來源未接一律回 503 not_wired（`what` 指出缺哪個來源），不回預設值、502 或一般 503：遠端分享站台缺主機世代（host authority）、主機連線（host links）或 instance 來源時，`admin.Resolve` 回 `admin.ErrNotWired`，portal 檔案列表／下載／上傳／附件檢查回 `what: share host`；instance 來源已接且回「無 instance」才代表確認用預設根目錄。分享設定未接時 `admin.BaseURL` 等回 LcUnavailable not_wired（已接但沒設 base_url 仍是 Rust 的 409 share_not_configured）。bot 連線未接時 info／messages／events 回 `what: bot links`；送訊來源未接回 `what: share prompts`；遠端分享 bot 送訊息時因額度計量未移植回 `what: remote share quota`（Rust 會經 ssh 實量）。
## 送達領域未移植邏輯的補齊（go-p3，#2545）

- `internal/launchrev`＝`am-base/src/launch_rev.rs`：`Of(bot)`（啟動相關設定正規化成 serde 相容 JSON 後取 FNV-1a 64，十六位十六進位；`Canon` 是那段 JSON）、`IsStale`、`Stamp`、`StampLiveRevision`、`StampIfMissing`。找不到 run 回 `sql.ErrNoRows`（Rust `RowNotFound`）。
- `internal/lifecycle/livedebt`＝`live_apply_debt.rs`：`Service` 實作 `prompt.LiveDebt`。`PersistAndCommit` 先落 `live_apply_debts`、同一交易把 runtime 快照寫回 `runs` 並刪帳、再蓋 `launch_rev`；落庫失敗記在記憶體並排背景重試（250ms 起倍增、上限 30 秒，run 不見就放棄）。蓋章失敗的契約照 Rust 分兩種：首次 `PersistAndCommit` 已提交快照就回成功、保留 `live_rev` 並排 DB-only 重試；`Retry`（含 `RetryOnce`）提交後蓋章失敗回錯、不發 bot status。`Retry`／`RetryOnce` 只寫 DB、不碰 TUI。`New` 對 nil 與具型別 nil 的依賴都回 `ErrMissingDeps`。`Recover` 是啟動復原步驟 30（`recover_live_apply_debts`）。與 Rust 的差異：帳與 worker 名單收在 `Service` 實例裡（Rust 是行程全域）。
- `internal/lifecycle/deferredlive`＝`deferred_live.rs`：`Service.Defer`／`IsDeferred`／`RetainBots`／`Schedule`（idle 邊，等 1.5 秒）／`ApplyOnce`；套用走 `prompt.Slash.ApplyLiveSettingWithRevision`。忙才放回、其餘收掉，每次發 `bot_changed`。每次取出套用都帶一個世代號：完成時套用中的不是同一世代（bot 被 `RetainBots` 刪掉、或已有新的套用）就不放回、不清除，刪掉的 bot 不會因 busy 復活（Rust 的 requeue 無條件放回，這裡刻意不同）。表收在實例裡。
- sendwire 接上：`Wiring.LiveDebt`（`SlashDeps.Debt`）、`Wiring.Deferred`、`prompt.CodexLive` 直接用 `live.Applier`（畫面讀寫走 `paneClient`，辨識器＝`tuiprompts.IsCodexModelMigrationPrompt`／`delivery.ReviewOpen`／`poller.PaneStillBusy`；模型預設強度查 `Ext.Models`，沒有就空字串）。`Wiring.SpawnBootVersionRead` 是 Rust 的 `spawn_boot_version_read`（knownLoops 的 `codex-live`）：每個 codex run 啟動時一次的背景讀取，走 `BgTasks`（關機會 join），不是常駐迴圈，所以不登記 `c.loops`；由 start 的 Effects 呼叫。
- cmd：`c.events.in.Queue.DeferredLive` 呼叫 `Deferred.Schedule`；復原步驟 30 `recover_live_apply_debts` 已登記。
- 對照表 `reports/go-p3-2545-test-mapping.tsv`。

## P3 建置名額快照（#2544，`internal/runners/buildcounts`、`internal/api/buildslots`）

- `GET /api/build-slots`（user_only：`deps.UserOnly` 與 `auth` 的 bot 路由政策表各擋一次，bot 憑證回 403 `user_only`；P2 群組 `build`，預設關閉或沒有 DB 時轉 Rust；store 一律包 deps 登記的 handle（`db.NewCoreStore(deps.Current().DB)`）：影子模式是影子寫池，由 Go 處理；正式模式是唯讀 handle，`NewCoreStore` 拒絕後照舊轉 Rust，Go 不寫 live DB；真實入口是 `cmd/shadow-replay`（import 本套件，`--p2-groups build` 時由 Go 回應並只回收影子複本的過期列），`--shadow-db` 的 listener 也由 Go 處理）：照 Rust `build_scheduler::status`＋`build_counts::enrich`。先在建置名額鎖內收掉過期的 held 列，再列 `build_slots`，補 `max_concurrent`／`cargo_jobs`／`test_threads`／`lease_ttl_secs`、`remote`（每台的最後健康結論）、`remote.hosts[].active／waiting`、`remote_runs`、`total_active／total_waiting`。DB 錯誤回 502 upstream。
- `[build]` 每次請求重讀 config.toml（同 Rust `build_fresh`）：讀不了、或整份設定（`config.Parse`，對應 Rust `parse_config`，其他區段型別錯誤也算）解析失敗，都沿用上一次成功的值並只記一次 WARN；檔案不存在（Rust mtime 為 None）沿用記憶體裡的值，從未讀到過就是預設。`max_concurrent` 可被 `AM_BUILD_MAX_CONCURRENT` 覆寫，照 `trim().parse::<usize>()`：去 Unicode 空白、接受一個前導 `+`，負號、重複正號、底線、溢位都看不懂；看不懂或 0 不採用，`cargo_jobs` 0→2、超過 256 夾到 256，`test_threads` 夾到 256，`lease_ttl_secs` 超出 10..=86400 視為解析失敗。`[build.remote]` 的展開、target 名稱、數名額腳本、遠端呼叫登錄與健康檔沿用 `internal/cmd/remotecargo`（`ParseBuildRemote`、`SlotCounts`、`ListRemoteRuns`、`ReadHealth`）。
- 每台的數名額探測最多 2 秒（再寬限 0.5 秒），結果（含失敗與逾時的 `null`）以 `target|remote_root` 快取 5 秒；讀不到的那台是 `null`、不算進合計，也不擋回應。指到本機熱池（`local`／`127.0.0.1`／`localhost`，且有 `$HOME`）的第一台扣掉本機 held 數（不低於 0），之後同機的不再扣。
- `buildcounts.Snapshotter.Snapshot` 即 `buildslots.Pusher` 的 `Snapshot`（#2552 B 組）；`buildcounts.SlotLock` 是要與 acquire／sweeper 共用的那把建置名額鎖，接線時傳同一把。影子模式不探測建置主機：handler 與 shadow 端的快照（給 Pusher）都用 `buildcounts.NewShadow`，探測換成 `ShadowProbe`，不跑會 `flock -n` 遠端 `.slots`／`.queue` 的計數腳本，各台 `active`／`waiting` 一律 `null`。與 Rust 對齊的細節：config.toml 變成空白時沿用記憶體裡的 `[build]`（`refresh_hot_sections`）；`AM_BUILD_MAX_CONCURRENT` 以 uint64 保存，不會溢位成負數；健康檔用 `internal/serdejson` 嚴格解碼（同 serde_json）：缺必填欄位、已知欄位重複、原始無效 UTF-8、孤立代理 `\ud800`、型別錯誤或尾端多餘資料都當讀不懂，改讀舊檔；沒有 `reason` 時回應為 `null`。這把鎖只在 Go 程序內互斥，Rust 的 acquire／renew／release 各拿自己的鎖；兩邊收過期 held 都只刪 `expires_at` 已過的列，重複執行結果相同（冪等），所以不需要跨程序共鎖。同機熱池判斷照 Rust `same_machine_slot_pool`：`local`／`127.0.0.1`／`localhost` 算同機，只看第一台同機主機，`[build.remote]` 關閉時不算，`max_concurrent = 0` 退回本機 build max，相對 `remote_root` 接在 HOME 下。HOME 照 Rust `var_os` 以「有沒有設」判斷（`os.LookupEnv`），設成空字串照樣扣同機熱池。shortcut：Go 的 `config.Parse` 與 Rust `parse_config` 的驗證條件未逐條對照，兩邊判定不同時以 Rust 為準再補。測試對照：`reports/go-p3-2544b-test-mapping.tsv`。
- `POST /build-slots/{acquire,renew,release}`（非 `/api`，P2 群組 `build`，`SelfAuthenticated`）：照 Rust `runners::build_scheduler` 的 `post_*` 與 `am_base::build_scheduler`。本體在 `internal/runners/buildlease`（`Lease.Acquire`／`Renew`／`ReleaseAs`，FIFO 號碼牌、每顆 bot 32 列上限、20 秒存活門檻、60 秒收 waiting、acquire 就地收過期 held），每次都在 `buildcounts.SlotLock` 底下（三個動作從頭到尾持鎖，handler 一律用這把共用實例）。acquire 的兩次回收照 Rust 各自先提交（第二次失敗時第一次已提交的刪除不還原），之後的查詢與唯一一筆寫入（發租或排隊）在同一個寫交易；發租失敗時回收照樣生效。DB 錯誤的 502 `message` 照 sqlx Display 寫成 `error returned from database: (code: <擴充碼>) <errmsg>`；回應用 `serdejson`（U+2028／U+2029 不轉義，同 serde_json）；`buildslots.Sweeper`（#2552）接線時也要拿同一把鎖。身份驗證照 Rust `authenticate`（bot hook token＋body `bot_id`、或 UI token，不可混用；受限分享 bot 403；查 DB 失敗 502）。回應與錯誤 body 逐位元組照 Rust（鍵排序同 `json!`）；acquire 的 `local_slot_dir` 照 Rust `Path::join`／`PathBuf::push` 依平台拼接、不正規化（Windows 認磁碟機與 UNC 前綴，分隔字元 `\`；只有磁碟代號的基底如 `D:` 不加分隔符，得 `D:.slots`；verbatim `\\?\` 的 `.`／`..` 正規化未移植），放進 JSON 前照 `Path::display().to_string()` 有損轉成 UTF-8（每段無效位元組一個 U+FFFD，`internal/utf8lossy`）。
- 表單只在 Go 確定與 `serde_urlencoded` 同解時才接手：`Content-Type` 開頭不是 `application/x-www-form-urlencoded`、超過 2 MiB、`url.ParseQuery` 失敗（含 `;`、壞的 `%`）、解碼後不是 UTF-8、必填欄位缺、已知欄位重複，一律轉 Rust（axum 的 415／422／413 由 Rust 回）。
- 影子守門：store 直接包 deps 登記的 handle（`db.NewCoreStore(deps.Current().DB)`），影子模式（`shadow.Env`／`P2HTTPDriver`）登記的是 `OpenShadowRW` 寫池，Go 自己處理；正式模式的 deps.DB 是唯讀 `db.Open`，`NewCoreStore` 拒絕而轉 Rust，零 live DB 寫入；租約路徑不呼叫遠端數名額探測、不建 `.slots` 目錄、不碰 herdr。測試對照：`reports/go-p3-2544-lease-test-mapping.tsv`。

## P3 主機 GitHub CLI 登入（#2481，`internal/runners/ghauth`、`internal/api/hostgh`）

- 路由群組 `hostgh`：`GET /api/hosts/{name}/gh`、`POST /api/hosts/{name}/gh/login`、`POST /api/hosts/{name}/gh/cancel`，全部 user-only（handler 內再驗一次）。`hostgh.Configure(hostgh.Runtime{GitHub: …})` 之前一律轉 Rust。裝置碼 session 只在記憶體，三條路由必須同時由同一邊服務，不可拆開。
- `ghauth.New(ghauth.Deps{Hosts, Exec, HTTP, Clock, Tasks})`：`Hosts` 是 `*hostauth.Manager`（`CurrentFence`／`Resolve`），`Exec` 是 `ports.HostExecPort`（本機與遠端同一條路，影子模式的拒絕埠因此也擋得住本機），`HTTP` 是 `ports.APIHTTPPort`（只打 github.com），`Tasks` 跑裝置碼輪詢，關機時一起取消。已在 `wireHostServices` 接上，`HTTP` 在影子模式是拒絕埠。每段腳本各自取當下的 fence；遠端前綴 `remote_path`。
- token 只經 stdin 餵給 `gh auth login --with-token`；`device_code` 與 token 收在不可印出的 `secret`，session、輪詢結果與 `Service` 的 `Format`／`LogValue` 只印固定字樣。對外錯誤一律先過 `RedactSecrets`，`LcError.Cause` 不帶原始錯誤。
- 裝置碼 session 以主機為鍵：重複登入先取消舊輪詢再建新的；取消、已登入都會中止輪詢；輪詢每次醒來都核對 `device_code`，被換掉就自行結束。
- 與 Rust 的差異：輪詢的取消函式與 session 同時放進表（Rust 先插入、起 task 後才補 handle，並行登入時可能把 handle 掛到別人的 session）；`expires_in`／`interval` 超過 2³² 秒時夾住；遠端行程被 signal 砍掉時錯誤文字是 `exit status: -1`。

## SQLite 維護：`PRAGMA optimize`（#2544 缺口，`internal/runners/dboptimize`）

對照 Rust `daemon/src/runners/db_optimize.rs`：啟動先跑一次，之後每 24 小時一次；每次在同一條連線上先 `PRAGMA analysis_limit = 1000` 再 `PRAGMA optimize`，失敗只記 log、迴圈不停。`Runner.Run` 交給 `appstate.Background.SpawnRestartable`（對應 Rust 的 `spawn_restartable`）。

- 連線池：`db.OpenRW` 的 authorizer 拒絕帶參數的 PRAGMA，所以只能交給擁有 DB 的寫入者連線池；`TestTheGuardedWritePoolRefusesOptimizeSoTheOwnerPoolMustRunIt` 鎖住這個現況。
- 接線：`wireRunnersDB`（`wire_runners_loops.go`）用 `db.OpenMaintenance` 另開不經 authorizer 的維護連線池（live 開資料目錄，shadow 開 shadow 工作目錄；存在 `c.run.maintenance`，關機時關閉），登記成可重啟的背景迴圈 `db-optimize`。Rust 端沒有測試，Go 測試是新補的守門。
## SQLite 連線池飢餓偵測（#2544 缺口，`internal/runners/dbpool`）

對照 Rust `daemon/src/runners/db_pool.rs`：每 30 秒看一次連線池，有閒置連線就跳過；沒有就在 5 秒內試取一條，取不到記 `sqlite_pool_health` 警告（`size`、`idle`、`max`、`waited_ms`，逾時的錯誤寫成 pool timed out），讓 DB 卡住的 runner 不必自己回報也看得出原因。`Runner.Run` 交給 `appstate.Background.SpawnRestartable`。關機途中被取消的試取不記警告（Rust 用 `select` 直接丟掉試取，同樣不記）。

- 接線：`wireRunnersDB` 拿 daemon 的主連線池（`c.conn`）登記成可重啟的背景迴圈 `db-pool`。Rust 兩條測試的對照在 `reports/go-p3-2544-dbpool-test-mapping.tsv`。

## 同一台主機大量 agent 不見的告警（#2544 缺口，`internal/goneburst`）

對照 Rust `daemon/src/gone_burst.rs`（行為見 SPEC 的 `gone_burst`，#1884）：`Burst.AfterExit` 收單一 run 收成 exited 的證據，`Burst.AfterSweep` 收 `sweep_dead_panes` 一次掃掉的 run；從 stopping 收尾的、原因不在 `CountedReasons` 的都不算。同一台主機 30 秒內有 3 顆以上不同的頂層 bot 就由 `Store.Push` 寫一則 `agents_gone_burst` 的 `ops_alert`，落在維護時段（`Store.Spans`）裡的不算。

- 未接線：`cmd` 沒有呼叫 `goneburst.New`，Go 的 run 收尾路徑也沒有呼叫 `AfterExit`／`AfterSweep`，所以目前 Go daemon 不會推這則告警。Rust 的呼叫點是 `daemon/src/app_ports_p8.rs` 的 `mark_run_exited`（`lifecycle::mark_run_exited_proved` 之後 `after_exit`）與 `runners/s6_l.rs` 的 `mark_run_exited`、`sweep_dead_panes`（`after_sweep`）；Go 的對應是 `queue.Service.MarkRunExited` 回傳的 `*ExitProof` 與各個收尾、掃描路徑，要逐一接上。

## 同一台主機大量 agent 不見的告警（#2544，`internal/goneburst`）

對照 Rust `daemon/src/gone_burst.rs`（行為見 SPEC 的 `gone_burst`，#1884）：同一台主機 30 秒內有 3 顆以上不同的頂層 bot 被收成 exited，就由 `Store.Push` 寫一則 `agents_gone_burst` 的 `ops_alert`（網頁推播白名單已有，`internal/webpush`）；從 stopping 收尾的、原因不在 `CountedReasons` 的、落在維護時段（`Store.Spans`）裡的都不算。

- 接線：會計入的每一條收尾路徑（對帳、herdr 事件、定時掃描 `pane gone`、default session、relay watch、刪除與重啟）都經過 `queue.Service.MarkRunExited`，它真的寫下 exited 時把 `ExitProof` 交給 `RunHooks.RunExited`；sendwire 轉給 `Ext.RunExited`，`cmd` 的 `wire_goneburst.go` 接到 `goneburst.Burst.AfterExit`。Rust 另有 `after_sweep`（`sweep_dead_panes`），Go 的定時掃描本來就走 `MarkRunExited`，所以 `AfterSweep` 沒有呼叫點。

## P3 一次性 Claude API 呼叫與帳本（P3-5i，#2469，`internal/services/ai/claudeapi`）

對應 `daemon/src/claude_api.rs` 的呼叫端（`complete*`、`complete_recorded`、保險絲、記憶體帳本、`spend.jsonl`）。測試對照：`reports/go-p3-5i-test-mapping.tsv`。

- `API.Complete(ctx, UseRequest, Options)`：兩層開關 → 組設定問題 → 模型歸屬（`ProviderOfModel`）→ 讀 key → 每小時名額（`MaxPerHour == 0` 不限）→ **送一次** → 記帳本；不重試。`Options` 對應 Rust 的 `complete_at_least`（`MinTimeoutMS`）、`complete_with_effort`、`complete_with_model`。
- 失敗也記用量：`claudeapi.Client.Send` 在非 2xx（含 429）時讀錯誤 body 的 `usage`，帳本的 token 累計照 Rust 把它算進去；`200` 但沒有文字或 `refusal` 用回覆自己的 `usage`。
- `API.Recorded`（Rust `complete_recorded`）：呼叫端自己管預算，只送一次並記帳本；`classify` 回空字串才算成功、才落花費檔。
- 花費檔 `{data_dir}/claude-api/spend.jsonl`：走 `ports.LocalFS`（目錄 0700、檔 0600、鍵排序同 serde_json），超過 512 KiB 在寫入時裁成最近 90 天；`ReadSpendSince` 只算 anthropic 的行（舊行沒有 `provider` 視為 anthropic）。
- 帳本 `Ledger`：最近 200 筆＋行程期間累計（總計、每用途、每供應商）；`SnapshotFor` 的 JSON 形狀同 Rust。

### 缺的地基與刻意不做

- 設定由 `claudeapi.Settings` 介面給（回一份已解析的 `Plan`），正式實作是 `wire_translate.go` 的 `aiConfig`。
- `Client` 照 Rust 連設定的 `endpoint`（不限官方主機、不跟隨轉址）；`OpenAIClient`（Rust `openai_text::OpenAiTextClient`）只連官方主機，`API.OpenAI` 為 nil 時回 `openai_not_configured`，不會改走 Claude。
- `StreamingClient` 給 changelog 翻譯用：逾時是每次讀取的閒置時間，整次上限 10 分鐘。
- 已知差異：`200` 但 body 不是 JSON 時 Rust 記 `empty text`、Go 記 `response body is not a messages reply`，兩者帳本分類同為 `bad_response`。

### 訊息翻譯流程（P3-5i 段三，`internal/msgtranslate`、`internal/lifecycle/judge/translate.go`）

對應 `daemon/src/message_translate.rs` 的寫入側（`translate*`、`post_translate`、問卷 `translate_questions`、`post_translate_report`）。紀錄列表側（`entry.go`、`checks.go`）是先前的單。

- `Service.Translate／TranslateWith／TranslateRedo`：快取命中 → 簡體本地轉換 → 負面標記 → 同一快取鍵 single-flight → 上游。上游最多兩次嘗試：本地檢查或 Jev 低於門檻就重試；`untranslated`／`partially_untranslated`／`japanese_output`／`markdown_structure` 且有 `retry_model` 時升級模型（effort 照設定），否則同模型 effort 往上一階；升級模型那一家不可用（`openai_not_configured`）退回 `claude-sonnet-5-5`。
- 快取檔 `{data_dir}/message-translate/{sha256}.json`（0600，走 `ports.LocalFS`）：欄位順序與省略規則同 Rust serde（`CacheEntry` 的 `omitempty`），`save` 沒帶 retros 時保留舊檔的 retros。重翻 60 秒內沿用剛寫好的譯文；重翻沒過不覆蓋舊譯文。
- 錯誤本體同 Rust `LcError`：品質沒過 422 `translate_rejected`（`reason`、`translation`、`detail`）；沒開或沒 key 409 `claude_api_not_configured`；OpenAI 沒開 409 `openai_not_configured`；其餘 502 `translate_failed: …`。
- Jev 忠實度檢查：`judge.Service.EvaluateTranslateFidelity`（Rust `check_jev`），verdict `translate_fidelity`、遮罩後各截 6000 字、fail-open。
- 問卷：一份一次呼叫、結構化輸出、id 與題數逐一核對，快取 `pq-{sha256}.json`。
- 回報：10 分鐘內同一則只送一次，送給專案的 manager bot。

接線（#2564，`cmd/agents-managerd-go/wire_translate.go`，路由在 `internal/api/aitext`，群組 `ai-text`，預設關）：

- 簡轉繁 `LocalZH` 在 `internal/msgtranslate/zhconvert`：內嵌 ferrous-opencc 0.4.0 的 s2twp 字典（gzip 後約 440 KB），圍欄碼、行內 code 與網址不轉。
- 設定由 `aiConfig` 供應：以 config store 為底，每次呼叫重讀 `config.toml`，只有 Rust `claude_fresh` 會熱重載的欄位取檔案值；檔案讀不到、空白或解析失敗就沿用上一份。
- 整個行程共用一顆 `claudeapi.API`，上游走 core 的 HTTP port（shadow 一律拒絕外連）；`retry_model` 設 OpenAI 模型時走 `OpenAIClient`，`[openai_api]` 沒開或沒金鑰才退回 `claude-sonnet-5-5`。
- 背景預翻 `message-pretranslate` 在 `pretranslate.New` 就訂閱事件匯流排，不會漏掉迴圈啟動前的訊息；訂閱只有一份，不重啟。
- 轉 Rust 的條件：群組沒開、非使用者請求、沒 `Configure`、讀問卷 body 中途斷線。`force`／`retranslate` 不是 `true`／`false` 或重複時由 Go 回 400。

### changelog 影響分析的 API 摘要（P3-5i 段四，`internal/services/ai/review`）

對應 `daemon/src/claude_review_api.rs` 全部，以及 `claude_review.rs` 的純函式（`task_text`、`changelog_body`）。

- `Service.Start`：同一把鎖內判斷「這一版有沒有人在跑」並占位（`pending`），背景最多三次 API 呼叫，驗證錯誤回饋進下一次 prompt；成功或 failed 都落帳，不退給 bot。自動請求不重試失敗，手動可以。
- 帳本 `{data_dir}/changelog-review/<kind>-<版>.json` 與 `fp-<sha256>.json`（0600、pretty JSON、欄位順序同 serde）；`pending` 超過 900 秒視為失敗；沒有指紋的舊摘要照讀。
- `ValidateAndRender`：`deny_unknown_fields` 嚴格解碼，結論尾巴（來源、模型、未實測）由 daemon 寫死。外部文字一律框成 DATA 引用，框的反引號比原文最長那串多一個（`FenceFor`）。
- herdr 成功後寫 `supervisor/AGM/herdr-update.last`（目錄不存在就不寫）。

`claude_review.rs` 的狀態與派工路徑在 `internal/api/aiapi/review.go`；共用分診的觸發（`claude_review/triage.rs` 的 `start`）在 `internal/api/aiapi/triage.go`，見 ai-api 段。設定由 `Service.Config` 注入。指紋的輸入與 Rust 的 `json!([...]).to_string()` 逐字相同。

### changelog 翻譯（`internal/services/ai/changelogtext`）

對應 `daemon/src/changelog_translate.rs` 與 `changelog_translate_stream.rs`。

- 帳本 `{data_dir}/changelog-translate/<指紋>.json`、封存 `changelog-translate-usage/`（目錄 0700、檔 0600、pretty JSON），格式與 Rust 相同，兩邊可互讀。行程第一次進鎖時把上次沒做完的嘗試標成 `interrupted`。
- `decide` 的順序：語言 → 帳本損毀 → 沿用涵蓋同一批原文的結果 → 自己的狀態（完成、進行中、等重試、次數用完）→ 每小時上限 → 同時上限 → 金鑰 → 落帳占位 → 送出。金鑰不進帳本。
- 設定用 Store 的值，不熱重讀檔案，同 Rust。

### 語音轉錄（P3-5i 段五，`internal/services/ai/voice`）

對應 `daemon/src/voice_transcription.rs` 與 `voice_audio.rs` 的容器結構檢查。

- `Service.Transcribe`：只收 user；上傳名額一次一件、同時只有一件轉錄；指紋＝`sha256(bot_id ‖ 0 ‖ 音訊)`。同一 `request_id` 重送回放 120 秒內的結果（含上游明確錯誤，不重打）；指紋不同回 `request_id_conflict`；結果過期後依 `voice_transcription_requests` 回 `transcription_expired`（已完成）或 `transcription_unconfirmed`。呼叫端斷線不影響背景轉錄。
- 上游只經 `ports.APIHTTPPort`（shadow 下不會真的打出去）：multipart 欄位順序 `model`、`prompt`、`languages[]`×2、`file`、`keywords[]`；45 秒逾時回 `transcription_timeout`，其他傳輸錯誤回 `transcription_unconfirmed`；回覆上限 64 KiB。
- `Container`：Ogg 分頁（序號、旗標、CRC）、MP4 box、WebM EBML（未知長度的 segment／cluster 補回實際長度）與 `OpusSamples`。SQL 三句與常數由測試對 Rust 原始碼逐字守門。

`Service.Validate` 接 `ValidateFormat`（軌數、codec 與 60 秒上限都驗）。HTTP 層在 `internal/api/aitext/voice.go`：只收使用者，multipart 只准 `request_id`、`audio` 各一次，body 上限 `MaxMultipartBytes`，讀取期限 30 秒；設定與金鑰每次重讀，`[openai_api]` 或 `voice_input` 沒開回 503 `voice_disabled`，金鑰讀不到回 503 `voice_key_unavailable`（不帶原因）。
## P3 語音轉寫（P3-5i，#2469，`internal/services/ai/voice`）

- `voice_transcription.rs` 的服務層（輸入檢查、單一上傳槽、結果快取與重播、上游請求與回應分類、`voice_transcriptions` 落地）在 `service.go`、`admissions.go`、`upstream.go`、`input.go`、`store_sql.go`；HTTP 走 `ports.APIHTTPPort`。路由 handler 在 `internal/api/aitext`。
- `voice_audio.rs` 的容器檢查在 `audio.go`（嗅探、Ogg 頁 CRC、MP4 box、WebM 串流 cluster 補長度）。時長檢查在 `demux*.go`，`ValidateAudio`／`ValidateFormat` 是服務預設的 `Validate`。
- 時長改成純解封裝，不引入第三方庫：
  - MP4：讀 `moov/trak` 的 `tkhd` 軌號、`mdhd` timescale、`stsd` 的 `mp4a`＋`esds`（OTI 0x40／0x66–0x68，AudioSpecificConfig 的 AOT 必須是 AAC-LC、取樣率、frameLengthFlag 決定 1024／960）。樣本來自 `stts`／`stsz`／`stsc`／`stco`／`co64` 與分段的 `trex`／`tfhd`／`tfdt`／`trun`。
  - Ogg：Opus 從 lacing 組回封包，第一包必須是 `OpusHead`，略過 `OpusTags`。
  - WebM：讀 `Info` 的 TimestampScale、`Tracks`、`Cluster` 的 SimpleBlock／BlockGroup（含 BlockDuration、DefaultDuration 與四種 lacing）。
  - Ogg 與 WebM 都用 `OpusSamples` 逐包累計。
- 單軌、codec、包數上限（Opus 24100、AAC 6100）、60 秒（樣本數與時間跨度兩者）與 Empty／Invalid／Unsupported／TooLong／DurationUnverified 的分類照 Rust 順序。
- 已知差異：
  - 不解碼 AAC，所以驗不出 AAC 負載本身損壞，只擋空樣本與超出檔案範圍的樣本。Rust 經 symphonia 解碼時會回 `invalid_audio`；Go 會放行，交由上游轉寫回錯。
  - Segment 之後的多餘頂層元素直接略過。
- 測試：`audio_test.go` 逐條轉譯 Rust 五條 voice_audio 測試，七個 fixture 內嵌在 `fixtures_test.go`（原始位元組）與 `fixtures_packed_test.go`（gzip＋base64）。這樣不放 testdata，避免觸發全樹檢查，也避開遠端同步過濾 `.mp4`。`demux_test.go` 自建 MP4（含分段）、WebM、Ogg 來驗各守門。
- portal（#2495）的檔案送出端還沒有呼叫 `EmbedLocal`／`EmbedRemote`（Rust `embed_photos`／`svg_response`）；`Deps.SvgCheck` 由組裝端以 `svgcheck.New(env, tracker).SpawnCheck` 接上。`RemindBot`（以 daemon 名義送後台訊息）由組裝端提供。

## P3 runners B 組：獨立背景迴圈（#2552）

都是領域套件，不碰 composition root；W2（#2521）接線時用 `SpawnRestartable` 登記。對外副作用只走 `ports`（`HostExecPort`、`LocalFS`、`Clock`、`BotLock`）與 `db.CoreStore`，影子模式由 port 的實作擋。逐條對照在 `reports/go-p3-2552-test-mapping.tsv`。

| 套件 | Rust | 節奏（第一拍＝先睡一個間隔，可取消） |
| --- | --- | --- |
| `lifecycle/lcaux.DefaultSessionPoller` | `runners/default_session.rs` | 8 秒；session 不在只記 debug，同一個錯誤只 warn 一次 |
| `runners/bgstuck` | `runners/background_stuck.rs` | 60 秒；每段背景工作只通知一次 |
| `runners/remotepurge` | `remote_purge.rs`（base＋runner） | 5 分鐘掃連著的遠端主機（每台各自一個 goroutine）；`SpawnSweep` 是主機連上那一刻的掃描（不看退避，關機後不開） |
| `runners/remotetrash` | `remote_trash.rs`（base＋runner） | 沒有自己的迴圈，由 remote-purge 每輪先呼叫 `GCHost`；`RestoreFor` 給還原 API |
| `runners/buildslots` | `runners/build_scheduler.rs`、`build_counts.rs` | sweeper 30 秒、推播 5 秒（有人聽 WS 且摘要有變才推） |
| `runners/pretranslate` | `message_pretranslate.rs` | 訂閱事件，不是定時；同時最多 2 則，失敗後冷卻 120 秒，關機時等在飛的結束 |
| `github` | `github.rs` | 偵測由 `HostScan` 觸發；issues 快取 120 秒 |
| `resetsnooze` | `reset_offer_snooze.rs` | 無迴圈 |
| `ledger`（`RedirectToDeputyInTx`、digest） | `ledger.rs` | 無迴圈 |

- `remotetrash` 的四段遠端腳本（`guard`／`restore`／`ids`／`gc`）以 `*.sh.tmpl` 內嵌，內容就是 Rust `format!` 字面值（`{{`、`}}`、`{name}` 寫法相同），`TestScriptsAreVerbatim` 逐字比對 `crates/am-base/src/remote_trash.rs`；改 Rust 腳本要同步這四個檔。逾時：還原 10 秒，其餘 30 秒。
- 補還原的退避（`remote_restore_backoff`）：第一次失敗等 5 分鐘、之後加倍、上限 6 小時；滿 12 次停止自動重試並發一則 `ops_alert`（`remote_restore_gave_up`，同一台同一顆只一則）。
- 尚未接上、需要別張票的部分：`buildslots.Pusher` 的 `Snapshot`（`/api/build-slots` 本體與 `[build]` 設定未移植）、`pretranslate.Translator`（#2469）、github issues／submodules 的 HTTP 路由、還原 API 呼叫 `RestoreFor`。
## P3 對帳後補開與被打斷的刪除／promote 補完（P3-4i 段 F，#2513，`internal/runners/reconcile`）

對照表：`reports/go-p3-2513-test-mapping.tsv`。

### 補開（`autostart_revive.rs`、`runners/autostart_revive.rs` → `revive.go`）

- `AutostartReviver` 實作段 E 留下的 `Reviver`：`SpawnRevive` 丟背景、不讓對帳呼叫端等；`Revive` 只在該主機開機那輪 autostart 已是 `Done`、herdr 不在維護中（讀不到維護狀態也不動）時逐顆處理。
- 資格（`eligible`）拿 bot 鎖前後各驗一次：bot 還在、autostart、不是 child、專案沒移交、仍在這台已連線的主機、沒有 active run、最後一個 run 就是遺失的那顆且退出原因是 `agent not found during reconcile` 或 `pane gone`。
- 同一顆 lost run 只決定一次（已有 `bot_lost:<bot>:<run>` 就不碰）；30 分鐘內 `restarted`／`failed` 滿 3 次只記 `backoff`。結果寫 supervisor inbox `bot_lost`（payload 欄位與 Rust 相同）。
- `SweepLostByPaneGone`／`RunPaneGoneSweeper`：每 30 秒撈最近 30 分內最後一個 run 是 `exited/pane gone` 的 autostart 非 child bot，依主機交給 `SpawnRevive`。
- 與 Rust 的差異：Rust 的 `shutdown` token 與 `background_tasks` tracker 對應 `ReviveDeps.Shutdown`（已取消就不再補開、等鎖時放棄）與 `Wait()`（等進行中的補開做完，之後不再收新的）；進行中的啟動與 DB 讀寫用 `context.WithoutCancel`，關機不會中斷已開始的啟動。`race_point` 改為測試鉤子 `beforeStart`。啟動 panic 記成 `failed` 並放鎖（Rust 的 `JoinError`）。
- 接線條件：`ReviveDeps.Boot` 給同一個 `*Runner`（`AutostartStatus`）；`Runner` 建構需要 `Reviver`，組裝端先建 reviver 並以晚綁定的轉接物件提供 `Boot`。`LockedStarter.StartBotLocked` 必須在呼叫端已持有的 bot 鎖內啟動、不可再取同一把鎖；`RunPaneGoneSweeper` 傳 daemon 生命週期 ctx；關機順序先取消 `Shutdown` 再 `Wait()`。

### 被打斷的刪除（`delete_intents.rs` → `deleteintents.go`）

- `DeleteRecovery.RecoverHost`：這台主機上還開著的 `delete_bot`／`delete_project` intent 各補一次，補不成丟背景照 `RecoveryRetryDelay` 重試；`DriveOnce` 認領一次並補一輪，失敗經 intents store 記帳（滿 5 次 `failed`＋AGM inbox）。
- 補完邏輯照 Rust：依序鎖住快照裡的 bot（`LockBotsInOrder`）→ 重讀 intent 仍是 `running` → 母 bot／專案還活著就 `abandoned`（config 已拿掉但軟刪未投影則報錯重試）→ 排 retention、清草稿、撤分享、逐顆停／軟刪／清目錄、發事件、`done`。停機不確定（`StopForDeleteLocked` 回錯）就不清目錄。
- handler 端的 `Begin`／`Abandon`／`Complete`／`SpawnRetry` 一併移植（`Begin` 走 `InsertClaimed`，寫不進去回 `LcUpstream`）。
- 停機、軟刪、清目錄、撤分享、清草稿、config 查詢、retention 排程屬尚未接線的模組，收在消費端介面 `DeleteWorld`；組裝端接上 `api::stop_for_delete_locked`、`soft_delete_child`、`lifecycle::purge_bot_dir`、`share::revoke_*`、`drafts::clear_keys` 的 Go 對應。`StopForDeleteLocked` 與 `SoftDeleteChild` 在呼叫端已持有的 bot 鎖內執行，不可再取同一把鎖。

### 被打斷的 promote（`promote_intents.rs` → `promoteintents.go`）

- `PromoteRecovery.RecoverHost` 只在 `local` 動、只收 `promote`；child 還在跑＝承諾之前，收回複製（`RemoveCreated`，反序）並 `abandoned`；否則往前補完：最終同步 transcript → 目標 bot 沒建就建 → 沒有 run 就種下 session（`started_at`＝`ended_at`）→ 沒真的起過就 native resume 啟動 → 收掉 child（只有 `Retired` 才排 retention）→ `done`。
- `finalize_staged_transcript`、`user_bot_cfg`＋投影、native resume 啟動、`child_retire` 經 `PromoteWorld` 注入；`CreatePromotedBot` 的實作要包含 Rust 的 `identity_fence::admit` 與 `admit_identity_still_exists`，`StartPromoted` 用 `resume_native`＋`resume_required`。
- 與 Rust 的差異：`FileIdentity` 解碼失敗的錯誤文字後半段不同（前綴 `the promote intent has invalid <key>: ` 相同）；背景重試掛在各自的 `tasks` 下，`Close()` 會取消並等它們（Rust 是脫離的 `tokio::spawn`）。
- 接線條件：`RunnerDeps.Boot` 的 `RecoverDeleteIntents`／`RecoverPromoteIntents` 接這兩個 `RecoverHost`；三種 intent 共用同一個 intents store 與同一個 boot id。

### 段 E 留下的 58 條對帳測試（`reconcile_tests/*`）

- 52 條已轉成 Go（`hostpass_adopt_test.go`、`autostart_compat_test.go`），對照見 `reports/go-p3-2513-test-mapping.tsv`；`reports/go-p3-2486-test-mapping.tsv` 原本的 `todo（段 F）` 已全數改寫。
- 6 條不在本套件：`mark_delivery` 的「只記第一次」、`default_session` 兩條（清睡眠標記、睡著後不收舊清單）、child 憑證經 router 的 e2e、schema migrate（Go 不做）。前三條 Go 尚無對應測試，接線那幾單要補。
- 帳號比對（`pane_identity`）、畫面校正（`codex_live`）、線索到達後排一輪對帳（`hookrecv`／`credential_spawn`）屬其他模組：本套件只驗交給它們的參數與下一輪對帳的結果。

## C 類路由的本體（P3-5k2，#2515）

`api/cclass` 的介面由下列套件實作；`cmd/agents-managerd-go/wire_hosts_services.go` 已接線（見 W6 hosts／cclass 的「主機服務」），`cclass` 群組沒開時仍轉 Rust。

- `internal/runners/hostshell`（`daemon/src/shell.rs`）：host shell 的開／列／讀／送字／送鍵／關。`cclass.ShellService{*hostshell.Service}` 是 `HostShells` 的實作。
  - 記憶體白名單（`Service` 內，重啟即空）＋`panes` 表兩份白名單；打字前一律即時複查（`LiveVerdict`），只快取 `ReadOnly` 3 秒，`Typeable` 不快取；讀不到就 409 `pane_state_unknown`。
  - 每台主機一把開啟鎖，名額（8）檢查與登記在鎖內；等鎖時呼叫端取消即放棄。
  - 驗證與後續輸入釘在同一個 herdr session（session 換了回 404）；pane id 被重用（workspace／tab 不同）視為不在。
  - 依賴：`Hosts.ClientFor`（主機不存在回 `LcNotFound("host")`、沒 session／沒連線回 `LcUpstream`，訊息由接線的實作照 Rust `client_for` 給）、`Hosts.Home`、`TrackedPanes`（`*reconcile.Panes`）、`SpawnHints`（`spawnhints.Store`）、`SideEffects`（清 shell 草稿、忘掉登入輔助、喚醒 shell stream）。
  - 接線條件：`Deps.Live` 與 `reconcile.Side.Live` 要是同一個 `panelive.Cache`（不給就自建，兩邊會各記各的）；正式環境只建一個 `Service`（白名單在裡面）。
  - 接線用的轉接：`hostshell.HostAccess`（`herdrport.Hosts`＋`hostauth.Manager` → `Hosts`）、`hostshell.Effects`（→ `SideEffects`；`Drafts` 給 `reconcile.Side`，`BindLogin(Assist.Forget)`、`BindStream(Hub.Wake)` 事後補，解掉 Service↔Assist、Service↔Hub 的相依環，沒綁就不做事）。
  - 推送串流的來源：`hostshell.NewStreamSource(Service, herdrport.Routes)` 實作 `shellstream.Source`，對照 `observe_client`／`read_quick`／`geometry_checked`：三者都先過白名單、釘住 session；只有 `GeometryChecked` 再問 herdr 是不是同一顆 pane。喚醒在 `SendText`／`SendKeys` 成功後由 `Effects` 發出（同 Rust），所以 `cclass.Runtime.ShellWake` 留空，兩個都接會多叫醒一次。
  - 地基小改：`reconcile` 匯出 `FactsFrom`、`(*Panes).CloseAndConfirm`。
- `internal/runners/loginassist`（`crates/am-base/src/login_assist.rs`＋`daemon/src/runners/login_assist.rs`）：登入 pane 的帳、畫面解析、送 code。`*loginassist.Assist` 的 `Status`／`SubmitCode` 即 `cclass.LoginAssist`。
  - 只認 daemon 自己開的登入 pane（`Reserve`→`Register`；`Reservation.Release` 對應 Rust 的 drop）；`(host, identity)` 同時只有一個登入流程；帳上 20 分鐘過期；shell 不在或 `created_at` 對不上就 404 並忘掉。
  - 送 code：先驗字元、再讀畫面、查前景程序、佔位（`code_sent`）、打字、複查同一顆 CLI 還在才按 Enter，不在就 `ctrl+u` 並回 409 `not_awaiting_code`；之後每 500 毫秒讀一次、最多 8 秒。網址與 code 不進 log。
  - 依賴：`Shells`（`*hostshell.Service`）、`Hosts.Fence`、herdr `PaneProcessInfo`、`Outcome.LoginFinished`（清 login prompt＋刷新 claude 登入到期）。接線條件：`hostshell.SideEffects.ForgetLogin` 接 `Assist.Forget`；主機重設時呼叫 `Assist.ForgetHost`；`identitylogin.Service` 用同一個 `Assist`（開 pane 前 `PruneDead`→`Reserve`，agy 的 watcher 每拍 `AgyAssistTick`）。
  - 前景程序比對逐一看 `argv` 與 `argv0` 的檔名，pid 沒給的也算一顆（同 Rust `Option<i64>` 比對）。裝置碼流程（`IsDeviceFlow`）是 codex 與 muse；muse 的畫面由 `ParseMuseScreen` 解析（#2561）。
  - `loginassist.HostAccess` 把 `hostauth.Manager` 與 `herdrport.Hosts` 接成 `Hosts`。
- `internal/runners/shellidentity`（`daemon/src/shell_identity_delete.rs`）：刪除一個由 shell 啟動檔直接宣告的 Claude `ccN` alias。`*shellidentity.Service` 就是 `cclass.ShellIdentityDeleter`。
  - 流程同 Rust：identity 獨占圍籬→取主機圍籬並在 `RunIfCurrent` 內執行→確認來源是 shell（config 同名優先）→引用檢查（bot／執行中 run／supervisor／supervisor_role，SQL 逐字）→worker `snapshot`→login shell probe→嚴格解析出唯一候選→`prepare`（回覆遺失改 `verify_backup`）→`commit`→寫後 probe→再查引用→同一世代才從工具快取移除並發 `HostChanged`。commit 之後任何一步失敗都做條件式還原，回覆帶 `backup_path`／`restored`。
  - 主機端 worker 是 `worker.py`（`go:embed`，守門測試與 Rust `HOST_WORKER` 逐字比對）。指令一律 `hosts.SHQuote` 組裝：遠端 `python3 -c '<worker>'`、請求走 stdin；本機多帶 `HOME=… SHELL=…`。worker 逾時 20 秒、probe 8 秒（`ports.WithExecBudget`＋context）。
  - 接線條件：`Hosts`＝`hostauth.Manager`、`Exec`＝`ports.HostExecPort`、`Identities`＝`shellidentity.CacheIdentities{tools.Cache, HostAuthority, config identities}`；`Fence`＝`shellidentity.ProcessFence{}`（轉接 `internal/identityfence`，與啟動路徑的 `Admit` 同一把；等待中呼叫端離開就放棄，晚到的鎖立即釋放）；`HostChanged` 接 host 事件。同主機鎖已在 `api/cclass` 的路由。
  - 已知差異：備份檔名的亂數來源是 `crypto/rand`（Rust 是 ULID），一樣取 SHA-256 前 32 碼。
- `cclass.DueRestarter` 的本體是 `reconcile.Bulk.RestartOneWhenDue`（`cclass.BulkDue` 轉接），不另寫一份。

## 主機 CLI 一鍵安裝（#2481，`internal/runners/cliupdate`、`internal/api/hostupdate`）

- `POST /api/hosts/{name}/cli-update`（P2 群組 `hostupdate`，`UserAndBot`，handler 解析 body 後以 `cliupdate.RefuseBotCaller` 回 bot 403 `ui_only`；`Configure` 前轉 Rust），對照 `daemon/src/cli_update.rs`。安裝鎖、reaper 與探測腳本逐字照 Rust；`LockedScript`／`LockedMark` 匯出給 agy 安裝用。
- `cliupdate.Service`：`Start`／`StartChained`（`chainID` 給 update_chain）、`RunningList`（`GET /api/state` 的 `cli_updates`）、`RecoverAtStartup`、`Close`。會動機器的四件事走 `Runner`，正式版 `Real` 以 `ports.HostExecPort`＋開始時的 fence 執行。
- 依賴以 `Deps` 注入：上游快照目標（`Upstream`）、`NoteInstalled`、`ForgetDiskVersion`、`HerdrUpgrading`。通知文字直接用 `codexupdate`／`upstreamupdate`／`updatewatch`。缺任何一個 `New` 回 `ErrMissingDeps`。
- `cmd` 接線在 `wire_hosts_cli.go`（`c.hostUp`，domain `host_updates`，排在 `host_services` 之後、`herdr_maintenance` 之前）：`Upstream`＝`c.hostUp.watch`、`HerdrUpgrading`＝`c.hostUp.registry.IsRunning`、重啟走 `c.hostSvc.bulk`。重啟 bot 的依賴還有缺（`c.restartGaps()`）時 `hostupdate.Runtime.Gaps` 不為空，路由轉 Rust。
- `RecoverAtStartup` 沒有呼叫端：組裝端只有影子模式，會接手 Rust 正在裝的。切到 Go 擁有 DB 的那一單才接，順序見下一節。
- 與 Rust 的差異：
  - 主機換代後 `HostExecPort` 直接拒絕舊 fence，不會像 Rust 沿原連線在舊機器上繼續跑新的指令；結果一樣是 `superseded`。讀版本也綁 fence（Rust 以主機名取目前連線）。
  - `cli_updates` 與 `cli_update_chain_members` 在同一個寫交易，成員寫不進時整筆回滾（Rust 寫了再刪）。
  - 請求中途斷線不影響已寫入的安裝列。`Close`（關機）時進行中的工作不寫終態、不送 `cli_update_done`，列留在 `running`，由下一顆 daemon 的 `RecoverAtStartup` 接手。
  - 接手名單收在 `Service` 實例裡（Rust 是行程全域）。安裝指令被訊號終止時文字是 `terminated by signal`（`ExecResult` 不帶訊號編號）。DB 錯誤字樣是 Go 驅動的，不是 sqlx 的。

## agy 安裝、升級串接與重啟閒置（#2481 #2499，`internal/api/hostchain`）

- P2 群組 `hostchain`，`hostchain.Configure` 前一律轉 Rust。`cmd` 已接（`wire_hosts_cli.go`）；`update-chain` 與 `restart-idle` 在 `RestartGaps` 不為空時轉 Rust，`agy/install` 不受影響。
- `POST /api/hosts/{name}/agy/install`（`UserOnly`，handler 再驗一次）：`internal/runners/agyinstall` 對照 `daemon/src/agy_install.rs`。平台探測與安裝腳本逐字照 Rust，包進 `cliupdate.LockedScript`（鎖檔 `$HOME/.agents-manager-agy-install.lock`）；同一台同時只裝一次是行程全域的集合。
  - `agyinstall.New(Deps)`：`Env`＝`NewReal(HostExecPort, hostauth.Manager, APIHTTPPort)`、`Hosts`＝`hostauth.Manager`、`Connected`、`Tools`＝工具快取、`Detector`＝`hostbaseline.Service`（裝完重新偵測）。
  - 給上游巡邏用：`(*Service).AgyInstall` 就是 `upstreamupdate.Installer` 的那個方法（忙碌回 `ErrInstallBusy`），`(*Service).Latest` 給 `Live.AgyLatest`。
  - 與 Rust 的差異：主機在執行前換代時 `HostExecPort` 拒絕舊 fence，回 `superseded`（Rust 沿原連線跑完才判）；manifest 最多讀 8 MiB；HTTP 與 JSON 的底層錯誤字樣是 Go 的。
- `POST /api/update-chain`（`UserAndBot`，bot 由 handler 回 403 `ui_only`，同 Rust）：`internal/runners/updatechain` 對照 `daemon/src/update_chain.rs`。`Service` 有 `Start`、`RunningList`（`GET /api/state` 的 `update_chains`）、`RecoverAtStartup`、`Close`。
  - 狀態以 `cli_update_chains`／`cli_update_chain_members` 為準；總時限 30 分鐘從 `started_at` 起算，重啟後接手不重新計時。
  - `updatechain.New(lifetime, Deps)`：`Updates`＝`*cliupdate.Service`、`Runner`＝同一顆 `cliupdate.Real`、`Hosts`＝`hostauth.Manager`、`Bulk`＝整個 daemon 唯一那顆 `*reconcile.Bulk`、`ScheduleIDs` 包 `cclass.ScheduleIDs`、`Events`。
  - 啟動時先 `cliupdate.RecoverAtStartup` 再 `updatechain.RecoverAtStartup`；**同一時間只能有一顆 daemon 跑恢復**，Go 與 Rust 並存時 Go 不可啟動。關機要先 `Close` 串接，再關 `cliupdate` 與 `Bulk`，否則「服務正在關閉」會被記成安裝沒開成。
  - 關機時進行中的串接不寫終態、不送 `update_chain_done`，由下一顆 daemon 接手。請求中途斷線不影響已開始的串接。
- `POST /api/bots/restart-idle`（`UserAndBot`，權限照 `policy_table.go`：使用者與 AGM 角色；handler 不再限 user-only，否則會擋掉 AGM 角色）：回 `reconcile.Bulk.Spawn` 的計畫。
  - 同一路徑的其他方法由共用路由層回 405（`Allow: POST`）：靜態段優先於參數段，不會落到 `/api/bots/{id}` 變成對名為 `restart-idle` 的 bot 操作。

## 身份登入／登出與工具安裝（#2481，`internal/api/hostlogin`）

P2 群組 `hostlogin`（預設關）；`cmd/agents-managerd-go/wire_hosts_login.go` 已接 `Identities` 與 `Installer`；`AgyLogout` 等 `c.run.quotaStore`；`Prelogin` 由 `wire_hosts_cli.go` 補上。`hostlogin.Configure` 之前一律轉 Rust，`Runtime` 的個別欄位沒給時只有用到它的路由轉 Rust。權限是 `UserAndBot`，過了授權層的 AGM bot 由 handler 回 403 `user_only`，不轉 Rust。

| 路由（都是 POST） | `Runtime` 欄位 | 實作 |
|---|---|---|
| `/api/hosts/{name}/identities/{identity}/login`、`…/logout`、`…/recheck`、`/api/hosts/{name}/kinds/{kind}/logout`（claude、codex、grok） | `Identities` | `identitylogin.Service` |
| `/api/hosts/{name}/agy/logout`、`…/kinds/agy/logout` | `AgyLogout` | `quota.AgyLogout` |
| `/api/hosts/{name}/kinds/{kind}/prelogin-update` | `Prelogin` | `identitylogin.Prelogin` |
| `/api/hosts/{name}/tools/install` | `Installer` | `toolinstall.Service` |

- 都只給使用者：bot 憑證由 `deps` 轉 Rust（`prelogin-update` 由 Go 回 403 `user_only`），handler 再驗一次。`tools/install` 的 body 有不認得的欄位或解析不過時轉 Rust。
- 開 pane 與送指令在同一個 `RunIfCurrent` 內，而且不跟著請求取消；送字失敗就關掉 pane、釋放登入名額。主機換代回 502。登入輸出只在 shell pane，不進 log、事件與回應。
- `identitylogin` 的 watcher 用開 pane 當時的 fence 與 session，每秒看一次，15 分鐘上限；主機換代就放手，不碰新機器的 pane。agy 登入中每 10 秒重驗一次。
- 預設帳號登出（`kinds/{kind}/logout`）另外等 pane 消失（最多 180 秒）再呼叫 `Detect`。
- `toolinstall` 同一 `(host, kind)` 同時只裝一個（409 `tool_install_in_progress`），收尾推 `tool_install_done`；帶 `via_bot_id` 時改送 prompt 給那顆 bot。
- `quota.AgyLogout` 與額度探測共用 `<host>#agy` 那把鎖，刪憑證、清額度快照、改登入旗標在同一個 fence 內。
- 接線條件：
  - `identitylogin.Deps`：`Hosts`＝`hostauth.Manager`（要用會發 ticket 的 `Fence`，不是 `CurrentFence`），`Shells`、`Assist` 與 `cclass` 用同一個實例，`Clients`＝`herdrport.Hosts`，`Recheck`＝`hostwire.IdentityRecheck`，`Prompts`＝`loginprompt.Service`，`Detect`＝`hostloops.Set.Detect`，`Muse` 由 cut 領域提供（沒給時只記 log）。
  - `identitylogin.PreloginDeps`：`InUse`＝`upstreamupdate.Live.InUse`，`Snapshot`／`NoteInstalled`＝`upstreamupdate.Watch`，`Install` 是 `wire_hosts_prelogin.go` 的 `loginInstaller`（claude／codex／muse 走 `cliupdate.Service`、agy 走 agy install、grok 走自更新，對照 Rust `install_once`），由 `wireHostUpdates` 補進 `c.hostSvc.login` 後重新 `Configure`。
  - `toolinstall.Deps`：`Detect` 對照 Rust `detect_with_fence`（含寫基線與 `host_tools_installed` 後續），必須把主機換代回成 `tools.ErrSuperseded`；`Prompts`＝lifecycle 的 `Prompt`。
  - `quota.AgyLogout`：`Deps` 與額度 poller 用同一份 `AgyDeps`（同一把 `Locks`）。
- muse：`tools.IdentityLoginCommand`／`IdentityLogoutCommand` 給 `MUSE_NO_AUTO_UPDATE=1 muse login`／`muse logout`，`InstallShellCommand`／`InstallPrompt` 與 Rust `install_shell_command`／`install_prompt` 相同（官方安裝腳本、`muse login`）；`muse-claude` 不是可安裝或登入的 CLI，回 400。
## 身份的新增、刪除與同步（#2473、#2481，`internal/api/hostidentity`、`internal/runners/identitysync`）

- `POST /api/identities`、`DELETE /api/identities/{name}`（P2 群組 `hostidentity`，`Configure` 前轉 Rust），對照 `daemon/src/api.rs` 的 `create_identity`／`delete_identity`。兩條都是 `policyUserOrAgm`：bot 要有總管角色；DELETE 另外放行 fleet operator（每次請求重讀名單）。handler 內各再驗一次。
- 設定寫入走 `projection.Service.UpdateAndProject`。刪除先查使用中的 bot，再進寫入；中間被別的 bot 用上時由設定驗證擋下，回 409 `identity still used by bots`（`detail` 同 Rust），race 點 `delete_identity_after_check`。
- 刪除後的順序：工具快取換成同名 shell 身份或移除 → 逐一清額度（原本有額度的才送 `quota_updated`，`quota: null`）→ 清該身份的模型快取 → `identities_changed`。
- 與 Rust 的差異：開始寫設定之後脫離請求生命週期，呼叫端斷線不會停在「設定寫了、事件沒送」。`tools.Kinds`＝`config.ProbedCLIKinds`，收 `muse`、不收 `muse-claude`，所以 `kind: muse` 可新增，`kind: muse-claude` 回 400（`kind must be claude, codex, grok, agy or muse`）。
- `GET /api/hosts/{name}/identities/sync-plan`、`POST /api/hosts/{name}/identities/sync`（只限 User），對照 `daemon/src/identity_sync.rs`。只同步 alias 與目錄，不讀、不寫、不回傳憑證；可同步的名字是 `cc`／`co`／`gk` 加 0–6 與 `ag1`–`ag6`。探測與寫入腳本是 `probe.sh`、`helper.py`（`go:embed`，與 Rust 的 `PROBE`／`HELPER` 逐字相同），請求走 stdin，先備份 rc、語法檢查過才換檔。
- 同一台主機的套用由每台一把的鎖排隊；取得鎖後才取主機圍籬與探測。遠端寫入開始後脫離請求生命週期，不會因呼叫端斷線停在「alias 寫了、設定檔沒寫」。
- 接線條件：`Configure` 需要 `Runtime` 全部欄位，其中 `Sync`＝`identitysync.New(Deps)`，`HostChanged` 接 `hostwire.HostChanges.HostChanged`，`ForgetModels(name)`＝`runaux.ModelsCache.ForgetIdentity`（清掉 `host/kind/identity` 第三段等於該名字的項目）。`cmd` 接線在 `wire_hosts_identity.go`：`identitysync.Service` 一律建好（`c.hostIDs.sync`），`Quotas` 要 `c.run.quotaStore`，它建起來之前不 `Configure`，整組轉 Rust。


### lifecycle run 補移植（go-p3 #2549）

- `internal/bottrash`：Rust `bot_trash` 的本機回收區（`bots-trash/<id>.<毫秒>`、`<id>.<kind>.<毫秒>`）。搬入、還原、過期與總量上限兩道清理、`*.deleting` 殘骸回收；目錄操作都走 `internal/fsbound` 的 fd 綁定呼叫，不跟隨符號連結。只有 unix 有實作。
- `runwire.StopTrash` 的 `MoveIn`／`GC` 直接用它；非 Live 模式拒絕搬資料目錄以外的路徑（share workspace 在 shadow 下不會被搬走）。
- `internal/lifecycle/clihooks`：本機 codex／grok／agy hook 安裝、對齊與開機修復（Rust `codex_hook`、`codex_kill_guard`、`grok_hook`、`agy_hook`、`trust::update_file`）。每一次讀寫都經 `ports.LocalFS`：shadow 模式下 W0 的 `shadowFS` 只准寫 shadow 目錄，家目錄（`~/.codex`、`~/.grok`、`~/.gemini`）的寫入一律被擋下、只記 warn。純合併與 kill 守門狀態在 `internal/agy`、`internal/codexhook`。
- 遠端（同套件 `remote.go`、`codex_remote.go`、`agy_remote.go`、`guard.go`）：codex／agy dispatcher 與設定檔安裝、對齊、移除，全部經 `HostExecPort` 帶 `HostFence`。讀改寫是 `trust.rs::update_remote_file` 的同一支腳本（`cksum` 圍欄、撞到改動重讀一次、暫存檔＋`mv`）。遠端守門腳本是 `internal/killguard/kill_guard.sh`（Rust `kill_guard.sh` 的複本），`Signature`／`NoteStarted` 讀寫 bot 目錄的 `guard.sig`。
- `setup.RefreshRemoteGuards`＋`runwire.GuardRefresher`：Rust `guard_refresh.rs`／`remote_guard.rs` 的熱更新（立刻、1、5、15 分鐘退避），結果寫進 `hostwire.GuardPending`。由 `hostConnPeers.AfterTighten` 呼叫 `c.lcRun.guards.Spawn`（`wireHostServices` 指派，排在 shim 補版與目錄權限之後），用 `c.lifetime()` 而不是連線的 ctx：Rust 也掛在 daemon 的背景工作，斷線不會中途取消，下一次重試前才看是否還連著。
- 復原步驟：150 `shim_refresh_at_startup`（換不動的 shim 推 `bot_shim_stale` inbox，專家專案另推 `ops_alert`）、160 `grok_agy_hook_heal`、170 `attach_reconcile_orphans`。
- `runwire.StopTrash`：share workspace 要落在 `share.folders_root`（讀不到設定就不搬）；主機共用旗標讀不到時當成共用、遠端目錄留在原地；hostauth 還沒接時附件清理把非本機主機一律當遠端、保留那一列。
- `internal/attachsweep`：Rust `attach::reconcile_orphans`（復原步驟 170 `attach_reconcile_orphans`）與 `sweep_unreferenced`（`attach-sweep` 迴圈，開機一次、之後每 6 小時）。本機刪檔走 `ports.LocalFS.Remove`、遠端走 `HostExecPort`：shadow 模式下兩者都被擋，列只在 shadow DB 轉成 failed，真的附件檔不動。
- 對照表：`reports/go-p3-2549-test-mapping.tsv`。

## 分享連結管理路由（#2564 M9，`internal/api/share`）

P2 群組 `share`（預設關），對照 `daemon/src/runners/share_admin.rs`：`GET`／`POST /api/bots/{id}/share`、`POST /api/bots/{id}/share/rotate`。`Configure` 之前整條轉 Rust。

- 只限使用者；bot 與 service 由認證層回 403 `user_only`，帶 child 憑證的請求照共通規則轉 Rust。
- 三條都先拿 `c.state.BotLocks` 的 bot 鎖，與 portal 同一把。關閉與換連結是先提交、再 `portal.Kick`、再送 `bot_share_changed`。
- 連結（含 token）只出現在成功回應的 `url`，不進事件、錯誤與 log。
- 看不懂的 body（含不認得的欄位）轉 Rust。
- `portal.Kick` 與事件都只在 Go 行程內：分享 portal 還由 Rust 服務時不可開這個群組，否則撤銷後 Rust 端已連上的訪客不會被踢。

## 推播、judge、mem 與 codex stop-hook 的寫入路由（#2564 M8、M16，`internal/api/miscwrites`）

P2 群組 `misc-writes`（預設關），接線在 `cmd/agents-managerd-go/wire_miscwrites.go`；`Configure` 之前整條轉 Rust，`Runtime` 的個別欄位是 nil 時只有用到它的路由轉 Rust。解析不過的 body、重複的 query 鍵一律轉 Rust。

| 路由 | `Runtime` 欄位 | 誰由 Go 處理 |
|---|---|---|
| `/api/push/*`（五條） | `Push`＝`webpush.Service` | 使用者（其餘由認證層拒絕） |
| `PUT /api/judge/settings` | `Judge` | 使用者；bot 轉 Rust |
| `POST /api/judge/collision-check` | `Collision` | 使用者與 bot（只有帶自己憑證的 bot 會成功，使用者得 403 `bot_only`） |
| `POST /api/mem/processes/kill` | `Mem` | 使用者；bot 轉 Rust |
| `GET /api/mem/processes/pane` | `Mem` | 使用者 |
| `GET /api/codex/stop-hook`、`POST …/trust` | `StopHook` | 使用者；bot（含 fleet operator）轉 Rust |

- `c.misc.push` 是唯一的 `webpush.Service`：在席、去重與檔案鎖都在這顆實例裡，推播迴圈與 `schedulePush` 共用它。shadow 下送推播的 port 是 `denyPort`。
- 推播內容的三個來源在 `wire_runners_pushtext.go` 與 `c.blockedText()`：值不值得推用 `c.lcPoll.judge`（出錯或沒有分數就照推）；譯文用 `c.run.translate`，就是 `wireAIText` 建的那一顆 `msgtranslate.Service`，跟網頁共用快取與每小時上限，等 20 秒、逾時或失敗用原文；blocked 的原因用 life 的 `promptBlockedText`。`ai_text` 排在 `misc_writes` 之後，所以譯文在呼叫當下才讀 `c.run.translate`。
- `PUT /api/judge/settings` 寫 `[judge]` 走 `config.Store`。有帶 token 時先寫同目錄的 0600 暫存檔，設定寫成功才 rename 過去；rename 失敗就還原設定並回 502。金鑰不進回應、錯誤與 log。shadow 下不讀金鑰檔，也寫不到 shadow 根目錄外。
- 撞題檢查用 `c.pending.judge` 那一顆 judge，回 202 後在背景跑；judge 停用或讀不到金鑰時仍回 202。
- 砍行程的守門都在 `memproc.Service.Kill`（重新取樣、同一顆行程、herdr 樹內、不是 herdr／daemon／bot）；pid 與 signal 的格式在查主機之前先擋。shadow 下取樣與送訊號都被拒。
- `c.misc.mem` 的 `Processes(ctx, host)` 與 `Sample(ctx)` 本機、遠端都能用，是 `GET /api/mem`、`GET /api/mem/processes` 遠端部分的待接點。
- stop-hook 逐主機（`local` 在前，其餘照設定檔順序）、逐 codex 身份回報；安裝與讀取都走 `lcRun.run.Base` 的 `Codex()`／`RemoteCodex(fence)`（`lifecycle/clihooks`），與啟動 bot 時同一把 CODEX_HOME 鎖；`config.toml` 只做文字層編輯。codex 版本用 `cliupdate.Real.Version`，讀不到就不帶失敗策略。shadow 下不讀使用者家目錄，本機項目一律 `unavailable`、`trust` 回 502。

## 遠端建置的設定路由（#2564 M15，`internal/api/buildremote`）

P2 群組 `build-remote`（預設關），接線在 `cmd/agents-managerd-go/wire_buildremote.go`；`Configure` 之前整條轉 Rust。權限是 `UserOrAgm`：使用者由 Go 處理，bot 的請求原樣轉 Rust（`UserAndProxiedBot`）。

- `PUT /api/build/remote`（`put.go`）：檢查順序與訊息照 Rust `put_settings`，存檔照 `commit_remote`，整段在一把行程內的鎖裡。① 新密碼寫成 `remote-cargo-password.<16 位 hex>.tmp`（建檔就是 0600、fsync）再 rename 成正式檔名；② `config.Store.Update` 一次換成新設定加 `password_id`；③ 才刪掉沒人指到的密碼檔。②失敗就刪掉剛寫的新檔，③失敗只記 warn。沒帶 `password` 沿用現在的、空字串改用金鑰。手改撞到回 409 `config_changed_on_disk`，其餘寫入錯誤回 502。密碼不進設定、回應與 log。
- 影子模式下讀寫的是 shadow 目錄的設定與密碼檔，看不到正式設定，`password_set` 也以 shadow 目錄為準。
- `[[build.remote.hosts]]` 沒寫 `user` 就是空的、一律不用密碼檔（密碼只屬於第一台），`remotecargo.targets()` 與 Rust 相同；空 user 的那台由 `checkTarget` 略過。
- 密碼檔解析、ssh 引數、探測與安裝腳本、逾時（90 秒、20 分鐘）、輸出解析都用 `internal/cmd/remotecargo` 那一份（`settings.go` 匯出）。
- 建置主機是 `[build.remote]` 的 ssh 目標，不是受管主機，沒有 `HostFence`。所以整條指令（`ssh … 'sh -c …'`；`host = "local"` 時是 `env -i … sh -c …`）經 `ports.HostExecPort` 在 daemon 這台的 fence 上執行，套件自己不起行程。shadow 的 `HostExec` 一律拒絕，兩條 `POST` 回 502，不連線。
- 密碼只走該行程的 stdin，由 shell 讀進環境變數再 `exec ssh`（stdin 換成 `/dev/null`）；不進指令列、回應與 log。
- 與 Rust 的差異：這台沒有 `ssh` 執行檔時，Rust 回 spawn 錯誤，Go 回 `exit Some(127)`，兩者都是 502；逾時會收掉整個 process group（Rust 只殺 ssh）；輸出超過 8 MiB 會截斷。

## muse 地基（go-p3，#2564 M1，`internal/muse`）

- `muse.go`＝`crates/am-base/src/muse.rs`（模型清單、額度、指令列），`identity.go`＝`muse_identity.rs`（身分、環境隔離、登入判讀、版本、影子目錄腳本），`hook.go`＝`muse_hook.rs`（hook 設定、payload 整形、從 session log 補使用者訊息）。除 `shadow.go` 外只有純函式與受限讀檔；模型與額度的輪詢由 M6 接。
- hook 接收（M5）：`internal/cmd/hook` 丟掉背景 thread 與被截斷的 `PostLLMCall`、`Stop` 補 `agm_user_text`；muse 的 hook 子行程不繼承 `AM_*`／`HERDR_*`／`XDG_*`，`--env-file <run 環境檔>` 先讀檔、檔裡沒有才讀環境（`AM_HOOK_TOKEN`／`AM_PORT`／`XDG_DATA_HOME`，`--token`／`--port` 旗標優先），run id 取檔名、讀不到檔只記 `hook.log` 一行照常送；`hookinbox.Accept` 入庫前 `Normalize`；`hookrecv.Classify` 正規化後只有 `SessionStart`／`Stop`／`StopFailure`／`Interrupt` 走 claude 分類，其餘忽略。`hookproc` 與 claude 同路的只有送出開回合、記 prompt id、接回 session 三處；認證失敗標登入含 muse（`loginline.HasLoginPrompt` 供 hook、終端備援與 `loginprompt` 共用，`StopFailure` 也標）；喚醒閒置、compact、權限通知都不含 muse（照 Rust）。
- Muse 完成事件可從收件匣的對應送出事件恢復回合歸屬。本機較早的完成事件不會收掉後來送出的回合。相同回合的不同回覆可修訂原回覆，並依可確認的事件順序採用較新的回覆。在後續追蹤期限內，已送出的通知如需更正，更正仍歸屬於原請求。 更正沿用原回合的內容揭露規則。
- 啟動注入：`setup.InjectedArgs` 把 hooks JSON 寫進 bot 目錄的 `muse-hooks.json`（0600），參數只帶 `-c hooks=@<檔案>`，由 `bin/muse`（`herdrshim/assets/muse.sh`＝`crates/am-base/src/muse_shim.rs` 的 `SHIM_SH`）讀檔展開。JSON 約 2 KB，直接放參數會被 `herdr.FitCommandLine` 的 900 bytes 預算截斷。本機與遠端同一條，檔案或 shim 寫不進去就不啟動；Windows 本機不帶 hook、記 warn。`muse` 在 `herdrshim.Shims()` 裡，開機與遠端重連只換已經有的。本機指令尾端帶 `--env-file <bot 目錄>/muse-hook-env/<run id>`、遠端 `hook.sh` 帶同路徑做第 4 參數，shim 在 pane 裡把 `AM_*`／`HERDR_*`／`XDG_DATA_HOME` 寫成每 run 一份 0600 檔（只留最新 3 份）才展開 hook；run id 不合法在寫任何檔案前回錯、不啟動（其他 kind 不受影響），帶 `AM_CHILD_OF` 的子 agent 改 `hooks={}`、不掛 hook、不寫檔。
- 更新（M8）：`upstreamupdate` 的巡邏、通知、自動安裝與登入前更新，以及 `cliupdate` 的安裝，都收 muse，網址、指令、鎖與逾時取 `internal/muse` 的常數；所有 kind 讀磁碟版本都帶 `MUSE_NO_AUTO_UPDATE=1`。照 Rust 不收 muse 的：自動更新設定頁、release triage。
- 更新後重啟：`reconcile.IsCandidate` 收 muse，通知由 `updatewatch`（每 30 秒）與 `cliupdate`（裝完、開批次之前）寫，對照 Rust `runners/muse_update.rs`。執行中的版本取 pane 前景行程的執行檔名 `muse-bin-<版本>`（`memproc.MuseVersionOf`），讀不出來就不寫；磁碟較新才寫 `muse.InstalledText`。
- muse 的背景工作數 pane 行程樹裡 muse 底下的 shell（`memproc.MuseBackgroundShells`，不含 hook 自己的），由 `bgjobsobs.Deps.Refresh` 記帳，`MuseShells` 由 `wireLivesweep` 指派。一鍵重啟按下去時的重讀走 `peers.RefreshBackgroundJobs`。
- `shadow.go`＝`ensure_shadow`：在 bot 或身分所在的主機執行 `ShadowSH`，經 `HostExecPort` 核對 fence；本機上限 20 秒、遠端 30 秒。啟動（`setup.PaneEnvForFence`）與身分登入（`identitylogin`）共用，失敗只記警告、照常繼續，同 Rust。
- 啟動（M4）：參數順序是 `LaunchArgs`、權限、HUD、`-c hooks=…`，之後才是模型、身分與 bot 自己的參數；`resume <id>` 接在最後（codex 才放最前）。pane env 合併完身分、bot 與 role overlay 之後才 `IsolatePaneEnv`；人設寫 `persona.md`，路徑放 `TBH_EVAL_APPEND_SYSTEM_PROMPT_FILE`，寫不進去就不啟動。pane 起好後另送 `PaneUnsetLine`，送失敗只記警告。子 agent 原地重啟不帶 `LaunchArgs`、HUD 與 hook，同 Rust。
- `LoginScreen` 的欄位與 `runners/loginassist.Screen` 相同、可直接轉型；定義放這裡是因為 Rust 的 `login_assist` 會呼叫 muse 的解析，反過來匯入會循環。
- `Option<bool>`／`Option<String>` 改成 `(值, 有沒有)`；`IsBackgroundThread`、`DataDir` 的 `XDG_DATA_HOME`、`Enrich` 的目錄以空字串代表沒有（Rust 對空字串與 `None` 的結果相同）。`Latest` 解析失敗時，冒號後面是 Go 的 JSON 錯誤文字，其餘錯誤訊息與 Rust 相同。
- `testdata/cases.json` 是輸入，`testdata/rust_golden.txt` 是 Rust 對每一筆的輸出（一行一筆 JSON），`rust_test.go` 逐位元組比對。重產：在 `crates/am-base/src/lib.rs` 暫時加 `#[cfg(test)] #[path = "../../../godaemon/internal/muse/testdata/golden_gen.rs"] mod muse_golden_gen;`，跑 `cargo test -p am-base --lib muse_golden_gen -- --nocapture`，取 `GOLDEN ` 開頭的行、去掉前綴寫回，再還原 `lib.rs`。
- 常數、事件表、`SHADOW_FN_SH` 與 `catalog_script` 另外直接讀 Rust 原始碼比對，`ShadowFnSH` 也比對 herdr shim 內嵌的那份；三個 Rust 檔與 muse fixtures 在 `scripts/ci-rules.tsv` 會觸發 Go。
- 對照表 `reports/go-p3-m1-test-mapping.tsv`。
