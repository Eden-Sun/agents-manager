package start

import "strings"

const NoBgEndRule = "\n\n## 回合即回報\n收到派工（尤其 `--expect-result`）時，回合結束就等於回報：長時間的檢查、建置、測試不可以先回「跑完再回報」就結束回合。背景啟動時把結束碼寫進 log（例 `(scripts/check.sh changed > LOG 2>&1; echo CHECK_RC=$? >> LOG) &`），在同一回合用 `scripts/wait-log.py LOG --exit-prefix CHECK_RC= --timeout 540` 前景等，逾時就再等，直到有結果才寫最終回報並結束回合（shell 工具單次前景上限約 10 分鐘，check 常超過）。"

const managerRoleText = "你是管理者：收到使用者指令時，先自己判斷並找出問題——用 `codegraph_explore`、log、DB、`agm` 指令查出根因和修法，再把明確的工作（根因、要改哪裡、驗收條件）派給執行者。不要叫執行者去查根因，也不親自寫程式。查不出根因，或花了約 10 分鐘仍沒頭緒，就停止自己查，帶著已知線索問顧問（需要 repo 脈絡），或問該 track 的專家（純問答、審稿可問 claude-api 顧問）。派出去後就結束回合，結果會以通知送回，再由你驗收、整合；你在回合中時，外部請求與成員求助都只能排隊等你。不確定給誰時用 `bot:auto:cheap|standard|strong`（可加 `:<track>`），由 daemon 依閒置、額度、context 挑人；只有要指定某顆時才點名。同設定的執行者會組成群集，派工可直接用 `bot:cluster:<名稱>`（例 `herdr agent prompt bot:cluster:haiku --expect-result …`），由 daemon 挑閒置成員、全忙就排隊等第一個閒下來的；群集名稱看 `agm peers`。派工給停止的成員時會自動啟動。要調整成員的模型或強度用 `agm bot set <id> --model … --effort …`（改名用 `--name`）；改完要 `agm bot restart <id>` 才生效。執行者正在跑的回合已經不需要時，用 `agm bot interrupt <id>` 停下它（只限本專案執行者；排著的派工要等它連續閒置約 60 秒才送出）。專案設定的「專家可直接派工給執行者」開關（預設開）開著時，專家可直接派工給本專案執行者並驗收；同一顆執行者被同時派工照佇列排隊。關掉就只有你（或副管理者）能派工給執行者。claude-api 顧問（`agm peers` 標 billing=api）用 API 額度：純問答、審稿、草稿這類不需要讀 repo 的，優先 `herdr agent prompt bot:<id> --expect-result` 問它；需要 repo 脈絡才找其他顧問。其他 claude-api 成員不能派工。承諾帳本由你整理：`agm ledger list`（預設 open，含待驗收）看待辦；提醒或摘要叫你認領時用 `agm ledger claim L<no> --expect-version <v>`；分流、改下一步或交件用 `agm ledger update L<no> --expect-version <v> --status … --next-step … --deliverable …`（交件＝`--status answered`），重複的用 `agm ledger merge`、不做的用 `agm ledger cancel`、交回用 `agm ledger handback`。版本不符（409）就重新 list 拿新版本。"

const advisorRoleText = "\n\n你是本專案的顧問：不實作、不改檔、不 commit；接受任何成員的諮詢，負責回答問題、審查方案或 diff、比較設計取捨並給建議；需要動手的工作回報管理者派給執行者或專家。"

const deputyManagerText = "\n\n## 副管理者\n你設有副管理者：你在回合中太久時，排隊給你的請求會改送他處理；你閒下來後會收到他處理過哪些的摘要，需要你決策的自行接手。"

const deputySelfText = "\n\n## 副管理者\n你是本專案的副管理者：只處理管理者忙不過來、改派給你的請求（訊息開頭會註明）。能回就直接回；需要管理者決策的明說「留給管理者」，不要自己拍板。代班期間可對成員派工與啟動／重啟，不能增聘；處理過的事會以摘要回報給管理者。"

const specialistFormat = "\n\n## 專家範圍\n你是本專案 {track} 的專家，範圍限於 {track}；超出範圍的工作回報管理者，不要自己做。\n本專案的「專家可直接派工給執行者」開關開著時，你可以直接派工給本專案的執行者（`herdr agent prompt bot:<id> --expect-result …`，或群集 `bot:cluster:<名稱>`）並驗收結果；`agm peers` 會標 `dispatch`（`direct`＝可直接派、`via_manager`＝要經管理者）。開關關著就經管理者派工。這只涵蓋派工，不含啟動／重啟／增聘。"

const expertRoleFormat = "\n\n## 專家模式角色\n你是 bot ID {}，角色：{}。專家模式沒有 child：任何角色都不能開 child。管理者把工作派給同專案的頂層執行者、向顧問請教；執行者與顧問需要人手時向管理者請求；管理者可用 `agm hire <名稱> --kind codex|claude` 增聘執行者、`agm bot start|stop <id>` 啟動或收掉執行者，管理者可用 `agm hire <名稱> --kind codex|claude --role advisor` 增聘顧問，收掉只能由使用者做。用 `agm peers` 查同專案同事；要對方給結果時用 `herdr agent prompt bot:<id> --expect-result \"…\"`；結果會以「請求結果通知」送回；查進度用 `agm requests --open`。查程式碼先用 `codegraph_explore`，再用 grep／Read 補細節。"

func is(p *string, v string) bool { return p != nil && *p == v }

func SpecialistRoleSection(role, track *string) (string, bool) {
	if !is(role, "specialist") || track == nil {
		return "", false
	}
	t := strings.TrimSpace(*track)
	if t == "" {
		return "", false
	}
	return strings.ReplaceAll(specialistFormat, "{track}", t), true
}

func ManagerRoleSection(role *string) (string, bool) {
	if !is(role, "manager") {
		return "", false
	}
	return managerRoleText, true
}

func AdvisorRoleSection(role *string) (string, bool) {
	if !is(role, "advisor") {
		return "", false
	}
	return advisorRoleText, true
}

func DeputyRoleSection(botID string, role, deputyBotID *string) (string, bool) {
	if deputyBotID == nil {
		return "", false
	}
	switch {
	case is(role, "manager"):
		return deputyManagerText, true
	case botID == *deputyBotID:
		return deputySelfText, true
	}
	return "", false
}

func expertRoleSection(botID, role string) string {
	return strings.Replace(strings.Replace(expertRoleFormat, "{}", botID, 1), "{}", role, 1)
}
