package core

import "context"

type botChangedSnapshotter interface {
	BotChangedPayload(ctx context.Context, botID string) (map[string]any, bool)
}

func buildBotChangedPayload(ctx context.Context, rt *Runtime, id string) map[string]any {
	if rt != nil && rt.Views != nil {
		if s, ok := rt.Views.(botChangedSnapshotter); ok {
			if payload, ok := s.BotChangedPayload(ctx, id); ok {
				return payload
			}
		}
	}
	return map[string]any{"bot_id": id}
}

func emitBotChanged(ctx context.Context, rt *Runtime, id string) {
	if rt == nil || rt.Emit == nil {
		return
	}
	rt.Emit("bot_changed", buildBotChangedPayload(ctx, rt, id))
}
