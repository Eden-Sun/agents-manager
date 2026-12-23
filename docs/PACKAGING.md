# 打包與安裝

正式打包的 daemon 是 Go release 產物（`scripts/ops/go-daemon-build.sh`）；本專案的 Blaze 開發入口不接管 release／跨目標建置。開發迭代與切換方式見 [BUILD-CACHE.md](BUILD-CACHE.md)。

## GitHub Release（Linux、macOS、Windows）

推 `v*` tag 時，[Release workflow](https://github.com/Eden-Sun/agents-manager/actions/workflows/release.yml) 建 Linux x86_64／arm64、macOS arm64 的 `.tar.gz` 與 Windows x64 的 `agents-managerd-<tag>-windows-x64.zip`（exe、`README-windows.md`、`LICENSE`），各附 `.sha256`。建置之前先看被 tag 的 commit 的 `ubuntu-ci` commit status：綠的才往下；還在跑或還沒有就每分鐘再看、最多等 60 分鐘，紅的或等到逾時就失敗、不建也不發（改 tag 一個 ubuntu-ci 測過的 commit，或等它轉綠後重跑該 job）。手動觸發（只建 artifact）不看這個狀態。四個平台都建成才發佈，並標成 Latest。說明取自 `docs/releases/<tag>.md`，檔案不存在發佈就失敗，所以打 tag 前要先合進 main。手動 dispatch 只產出 artifact，用來在打 tag 前確認四個平台都建得出來。

Windows 在 GitHub-hosted `windows-latest` 上用 MSVC 建置，不跑測試（使用者 2026-12-02），真機驗證有限。安裝、啟動檢查、限制和回報問題方式見 [Windows 說明](README-windows.md)。MSI、Windows Service、自動更新與程式碼簽章未做。Ubuntu 本機仍只做 Windows GNU 交叉檢查。
