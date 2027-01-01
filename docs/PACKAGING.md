# 打包與安裝

正式打包的 daemon 是 Go release 產物，由 `scripts/ops/go-daemon-build.sh` 建置（網頁一起嵌入）。開發時的建置與快取見 [BUILD-CACHE.md](BUILD-CACHE.md)。

## GitHub Release（Linux、macOS、Windows）

推 `v*` tag 時，[Release workflow](https://github.com/Eden-Sun/agents-manager/actions/workflows/release.yml) 建 Linux x86_64／arm64、macOS arm64 的 `.tar.gz` 與 Windows x64 的 `agents-managerd-<tag>-windows-x64.zip`（exe、`README-windows.md`、`LICENSE`、`THIRD_PARTY_NOTICES.md`），各附 `.sha256`；`.tar.gz` 內含執行檔、`LICENSE`、`THIRD_PARTY_NOTICES.md`、`README.md` 與 `README.zh-TW.md`。建置之前先看被 tag 的 commit 的 `ubuntu-ci` commit status：綠的才往下；還在跑或還沒有就每分鐘再看、最多等 60 分鐘，紅的或等到逾時就失敗、不建也不發（改 tag 一個 ubuntu-ci 測過的 commit，或等它轉綠後重跑該 job）。手動觸發（只建 artifact）不看這個狀態。四個平台都建成才發佈，並標成 Latest。說明取自 `docs/releases/<tag>.md`，檔案不存在發佈就失敗，所以打 tag 前要先合進 main。手動 dispatch 只產出 artifact，用來在打 tag 前確認四個平台都建得出來。

打包前每個平台都用剛建好的執行檔做冒煙測試。Linux 與 macOS 跑 `python3 scripts/fresh-install-smoke.py target/release/agents-managerd`：空的 HOME、PATH 上沒有 herdr，確認第一次啟動撞到被占用的 7788 之後仍能正常啟動兩次、網頁與 token 都拿得到、對外存取維持關閉、目錄 0700 與檔案 0600，以及刪掉 `config.toml` 但資料庫還在時拒絕啟動；自己寫的 `config.toml`（一般檔與 symlink）沒有 `external_access` 時，撞埠後再啟動也維持關閉。腳本自己占用 7788，該埠已有服務時不跑；在正式機上只能放進隔離網路的沙箱跑。Windows 跑 `scripts/windows-smoke.py`。

**可直接升級的最舊版本是 v0.3.2（schema 118）**：第一次啟動會先備份成 `agents-manager.sqlite3.v118.bak` 再逐版升級，Homebrew 從 v0.3.2 `brew upgrade` 不必先經過 v0.3.3。更舊的資料庫要先備份，用 v0.3.3 升到 122。

Windows 在 GitHub-hosted `windows-latest` 上建置；release workflow 不跑整套測試（使用者 2026-12-02；四個平台建置前只跑 `internal/buildid` 的單元測試，建置後做上面的冒煙測試），真機驗證有限。安裝、啟動檢查、限制和回報問題方式見 [Windows 說明](README-windows.md)。MSI、Windows Service、自動更新與程式碼簽章未做。Ubuntu 本機的 `scripts/check.sh` 只對 Windows 做 Go 交叉編譯與 `go vet`，不跑 Windows 測試。
