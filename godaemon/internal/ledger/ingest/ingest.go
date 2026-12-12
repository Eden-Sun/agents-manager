package ingest

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Deps struct {
	Store      *db.CoreStore
	AutoIngest func(ctx context.Context) bool
	Emit       func(ctx context.Context, kind string, payload map[string]any)
}

type Service struct{ d Deps }

var _ prompt.Ledger = (*Service)(nil)

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.AutoIngest == nil || d.Emit == nil {
		return nil, errors.New("ledger ingest: store, auto_ingest or emitter not wired")
	}
	return &Service{d: d}, nil
}

func (s *Service) IngestUserPrompt(ctx context.Context, relay prompt.RelaySrc, bot ports.BotID, msgID, turnID, text string) {
	if !s.d.AutoIngest(ctx) {
		return
	}
	if relay.From != nil || relay.Unverified || relay.Daemon || relay.QueueClass != ports.QueueClassUser {
		return
	}
	item, err := ledger.IngestIfManagementMessage(ctx, s.d.Store, string(bot), msgID, &turnID, text)
	if err != nil {
		slog.Warn("帳本收件失敗（訊息已經收下）", "bot", bot, "error", err)
		return
	}
	if item != nil {
		s.d.Emit(ctx, "ledger_updated", map[string]any{"project_id": item.ProjectID, "source_message_id": item.SourceMessageID, "item_id": item.ID})
	}
}

func (s *Service) IngestStartPrompt(ctx context.Context, relay start.Relay, bot ports.BotID, msgID, turnID, text string) {
	s.IngestUserPrompt(ctx, prompt.RelaySrc{From: relay.From, Unverified: relay.Unverified, Daemon: relay.Daemon, QueueClass: relay.QueueClass, Auth: relay.Auth, ReplyJSON: relay.ReplyJSON}, bot, msgID, turnID, text)
}
