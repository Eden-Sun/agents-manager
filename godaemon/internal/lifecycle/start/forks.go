package start

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ForkSources interface {
	ForkFrom(ctx context.Context, bot ports.BotID) (*string, error)
}

type NamingPolicy interface {
	AgentName(projectLabel string, bot ports.BotID) string
}

type forkSource struct {
	SessionID string
	SourceBot ports.BotID
}

func (s *Service) unsettledFork(ctx context.Context, bot ports.BotID) *forkSource {
	var sid, source sql.NullString
	found, err := s.queryRow(ctx, sqlUnsettledFork, []any{bot, bot}, &sid, &source)
	if err != nil || !found {
		return nil
	}
	return &forkSource{SessionID: sid.String, SourceBot: source.String}
}

func (s *Service) latestNativeSessionID(ctx context.Context, bot ports.BotID) (*string, error) {
	var sid sql.NullString
	found, err := s.queryRow(ctx, sqlLatestNativeSessionID, []any{bot}, &sid)
	if err != nil || !found {
		return nil, err
	}
	return &sid.String, nil
}

func (s *Service) PendingFork(ctx context.Context, bot db.Bot) (*forkSource, error) {
	source, err := s.d.Forks.ForkFrom(ctx, bot.ID)
	if err != nil || source == nil {
		return nil, err
	}
	own, err := s.latestNativeSessionID(ctx, bot.ID)
	if err != nil || own != nil {
		return nil, err
	}
	sid, err := s.latestNativeSessionID(ctx, *source)
	if err != nil {
		return nil, err
	}
	if sid == nil {
		slog.Warn("fork source has no session; starting without a fork", "bot", bot.Name, "source", *source)
		return nil, nil
	}
	return &forkSource{SessionID: *sid, SourceBot: *source}, nil
}

func (s *Service) isFirstContact(ctx context.Context, bot db.Bot, runID ports.RunID) (bool, error) {
	conv, err := s.conversationID(ctx, bot.ID)
	if err != nil {
		return false, up(err)
	}
	var seen int64
	if _, err := s.queryRow(ctx, sqlFirstContact, []any{bot.ID, runID, conv}, &seen); err != nil {
		return false, up(err)
	}
	return seen == 0, nil
}

func (s *Service) forkIdentityNote(ctx context.Context, botID ports.BotID) (*string, error) {
	var sourceID, sourceName, label sql.NullString
	found, err := s.queryRow(ctx, sqlForkSource, []any{botID}, &sourceID, &sourceName, &label)
	if err != nil {
		return nil, err
	}
	if !found {
		from, err := s.d.Forks.ForkFrom(ctx, botID)
		if err != nil || from == nil {
			return nil, err
		}
		if found, err = s.queryRow(ctx, sqlForkConfigSource, []any{*from}, &sourceID, &sourceName, &label); err != nil || !found {
			return nil, err
		}
	}
	var agent sql.NullString
	if _, err := s.queryRow(ctx, sqlSourceAgent, []any{sourceID.String}, &agent); err != nil {
		return nil, err
	}
	sourceAgent := agent.String
	if !agent.Valid {
		sourceAgent = s.d.Naming.AgentName(label.String, sourceID.String)
	}
	children, err := s.queryStrings(ctx, sqlSourceChildren, sourceID.String)
	if err != nil {
		return nil, err
	}
	list := "（目前沒有已知 child）"
	if len(children) > 0 {
		list = strings.Join(children, "、")
	}
	note := "你是從 " + sourceName.String + "（agent 名 " + sourceAgent + "）fork 出來的新 bot。來源對話裡的 child " + list +
		" 屬於來源 bot，不屬於你。派工或操作 child 前，先確認 `$AM_AGENT_NAME`，並用 `herdr agent list` 確認 child 屬於自己。" +
		"來源對話最後若有沒做完的回合或工作，那是來源 bot 的，由它自己做完；不要接著做，等派給你的訊息再開始。"
	return &note, nil
}
