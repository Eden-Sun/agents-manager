package composerdraft

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	CodexMigrationHint       = "Codex 正停在模型升級提示，請到「終端」選 Try new model 或 Use existing model。daemon 不替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	CodexUpdateHint          = "Codex 更新提示等待選擇：啟動時跳出「Update available」選單（預設選 1. Update now）擋在輸入列前面。請到「終端」選 2. Skip（或 3. Skip until next version）；daemon 不替你選更新，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	CodexRateLimitSwitchHint = "Codex 正在問要不要為了降低額度消耗切換模型；請到「終端」選擇，daemon 不會替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	CodexHookReviewHint      = "Codex 停在「Hooks need review」審核框（有新的或改過的 hook 還沒信任），擋在輸入列前面，訊息送不進去。重新啟動這顆 bot 即可（AG Man 啟動時會清掉自己留下、未信任的 hook；不會自動按鍵，也不會把訊息打進審核框）；排隊的訊息會在重啟後繼續送出。"
)

func CodexDialog(plain string) (code, hint string, ok bool) {
	switch {
	case delivery.ReviewOpen(plain):
		return "codex_hook_review", CodexHookReviewHint, true
	case tuiprompts.IsCodexModelMigrationPrompt(plain):
		return "codex_migration", CodexMigrationHint, true
	case codexupdate.UpdateMenuOpen(plain):
		return "codex_update_menu", CodexUpdateHint, true
	case live.RateLimitSwitchPromptOpen(plain):
		return "rate_limit_switch", CodexRateLimitSwitchHint, true
	}
	return "", "", false
}
