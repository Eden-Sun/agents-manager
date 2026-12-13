# 容量測試（soak）

只在 3060 隔離環境跑，經 `scripts/go-remote.sh` 送過去。不要在開發機上跑：harness 會啟動 daemon 行程。

## 準備

1. Go 二進位（帶 `soak` build tag，多一個 pprof 監聽，沒有設 `AGM_SOAK_PPROF` 就不開）：
   `bash scripts/go-remote.sh sh -c 'go build -tags soak -o $HOME/agm-soak/agm-go-soak ./cmd/agents-managerd-go'`
2. 合成資料庫（70 顆 bot、12,620 筆 run、約 30 萬則訊息、約 700 MB；旁邊會產生 `.config.toml`）：
   `bash scripts/go-remote.sh python3 ../scripts/ops/go-front/soak/make_db.py --schema internal/schemaguard/fresh.sql --out $HOME/agm-soak/agents-manager.sqlite3 --content-bytes 1300`
3. Rust 對照用既有的除錯建置 `~/agm-rust-cmp/target/debug/agents-managerd`（只讀，不重建）。

## 執行

`scripts/ops/go-front/soak/run.sh LABEL [PHASES] [soak.py 參數…]`

依序對 go、rust 各跑一次，結果寫到 `$AGM_SOAK_OUT/LABEL/{go,rust}.json`，狀態寫到 `status`。
階段：`ready`（啟動到 healthz 穩定 200）、`idle`（閒置取樣）、`api`（七個唯讀 GET 的 p50／p95）、`burst`（20 顆假 bot 同時出字，量 ack、/ws 推播、訊息可見）、`shutdown`（SIGTERM 到退出）。

每次跑都複製一份資料庫到 `$AGM_SOAK_WORK` 底下的新目錄，原始資料庫不動。HOME、XDG_RUNTIME_DIR、herdr socket 都在該目錄內；herdr 與 claude／codex／grok／agy 是假的（`exit 0`）。埠隨機，避開 7788 與 7791。
