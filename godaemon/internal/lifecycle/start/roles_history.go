package start

import "github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"

const historyRuleText = "\n\n## 改動前先查歷史、決定寫進文件\n改既有程式前，先看那幾行最近的歷史（`git log -L <起>,<迄>:<檔>` 或 `git log -p -- <檔>`），弄清楚為什麼現在是這樣；要推翻之前的修正或使用者拍板過的做法，先跟使用者確認。使用者拍板或你驗收的決定，在同一個 commit 寫進 `docs/UI-DECISIONS.md`（UI）或 `docs/SPEC.md`（行為）。compact 之後以文件與 git 歷史為準，不憑記憶。"

func HistoryRuleSection(kind string, role *string) (string, bool) {
	if kinds.Harness(kind) == "claude" || !(is(role, "manager") || is(role, "specialist")) {
		return "", false
	}
	return historyRuleText, true
}
