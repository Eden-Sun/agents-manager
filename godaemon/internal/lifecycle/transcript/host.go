package transcript

import "context"

type Host interface {
	MessageAdded(ctx context.Context, botID string, messageID string)
	TurnUpdated(ctx context.Context, turnID string)
	ConsumeResume(ctx context.Context, bot BotRow, run RunRow, sessionID string) error

	SiteFor(ctx context.Context, bot BotRow, run RunRow) (Site, bool, error)
	GrokHome(ctx context.Context, bot BotRow) (string, error)
	AgyHome(ctx context.Context, bot BotRow, run RunRow) (string, bool, error)
	ClaudeRoots(ctx context.Context, bot BotRow, run RunRow) ([]string, error)
	HerdrSession(ctx context.Context, run RunRow) (string, bool)
	PanePIDs(ctx context.Context, run RunRow) ([]int32, error)
	EchoTexts(ctx context.Context, turnID string) ([]string, error)

	RecordRuntime(ctx context.Context, bot BotRow, run RunRow, text string)
	RecordStatus(ctx context.Context, bot BotRow, run RunRow, text string)
}
