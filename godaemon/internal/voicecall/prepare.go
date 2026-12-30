package voicecall

import "context"

func (s *Service) Prepare(ctx context.Context, botID string) { prepare(ctx, s.Bots, botID) }

func (p *Pool) Prepare(ctx context.Context, botID string) { prepare(ctx, p.Bots, botID) }

func prepare(ctx context.Context, bots Bots, botID string) {
	bot, err := bots.Bot(ctx, botID)
	if err != nil || !bot.Supported || !bot.Running || ctx.Err() != nil {
		return
	}
	if _, err := bots.Process(ctx, botID, bot.RunID); err != nil || ctx.Err() != nil {
		return
	}
	_, _ = bots.Composer(ctx, botID, bot.RunID)
}
