---
name: verify
description: 在這個 repo 準備 git commit 程式碼改動之前執行：worker 跑 `scripts/check.sh quick`（輕量 4 核閘），lead 只在規則表列的情況（合併帶進同套件的別人改動、有衝突、核心路徑）才跑 `scripts/check.sh changed`。Run right before committing code in agents-manager; check.sh itself skips docs-only changes.
---

# verify：commit 前的快速閘

commit 之前（含 worktree 裡），在**自己的 worktree** 跑這一行（worker 預設入口）：

```bash
CHECK_MAX_LOAD=16 scripts/check.sh quick
```

lead 不重跑 worker 已在同一個 commit 跑過的檢查；只有合併帶進同套件的別人改動、有衝突、或改到核心路徑時才跑這一行（會排隊，一次跑一份；規則表在 `docs/AGENT-VERIFY.md`「哪種改動跑什麼」）：

```bash
CHECK_MAX_LOAD=16 scripts/check.sh changed
```

- `quick` 與 `changed` 都跟 `origin/main` 比（commit 差異＋還沒提交的改動），依改到的路徑決定跑哪些：web／ops／ob／go。`quick` 只測改動與直接 import 的 Go 套件（`-race`，最多 4 核）與相關的 `cmd/agents-managerd-go`（無 `-race`），改到 `schemaguard`／`auth/policy`／`db`／`ports`／`go.mod` 時自動退回 `changed`。
  判斷全在 `scripts/check.sh`、`scripts/check-go-quick.sh` 與 `scripts/ci-changed-parts.sh`，**這裡不重寫、也不要自己挑指令跑**。
- 只有文件類改動時它會印「只有文件類改動，不用跑」就結束；其他情況照跑，不自己判斷略過。
- 分支不是從 `origin/main` 切出來時，才多帶 base：`scripts/check.sh quick <base>` 或 `scripts/check.sh changed <base>`。
- **不建置、不測試 Rust**：`daemon/`、`crates/`、`xtask/` 是凍結的對照，check.sh 不編 Rust；不要自己補跑 cargo，也不要為了「保險」等 GitHub Actions。
- 整樹測試是另一道、非同步的關卡：Ubuntu 背景的 `ubuntu-ci`（commit status）會依成功基準驗 main HEAD 的受影響部分，main 安靜 20 分鐘後（最遲每 24 小時）在背景補全部測試，**不在 commit 的 critical path 上**，推完就做下一件事。

- 被派工時回合結束就等於回報：check 若丟背景，結束碼要寫進 log（`echo CHECK_RC=$? >> LOG`），同一回合用 `scripts/wait-log.py LOG --exit-prefix CHECK_RC= --timeout 540` 等到有結果（逾時再等）才回報，不可先回「跑完再回報」就結束回合。

## 結果怎麼處理

- **綠**：才可以 commit，回報時如實寫跑了哪一個（例「`scripts/check.sh quick` 通過」）。
- **紅或中途失敗**：不可宣稱已驗證、不可說 ready-to-commit。先修到綠；修不了就在回報裡寫出 blocker（哪個步驟、錯誤訊息）。
- 別人的 WIP 讓編譯掛掉、而你的改動本身沒問題時，照 repo `AGENTS.md`「驗證」那段，對你 staged 的內容驗，不要碰別人的檔。

詳細驗證規則見 `docs/AGENT-VERIFY.md`，提交規則見 repo 根目錄 `AGENTS.md`。
