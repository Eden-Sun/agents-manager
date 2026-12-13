package askanswers

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localHost       = "local"
	sqlHostGenOfRun = "SELECT host_generation FROM runs WHERE id = ?"
)

type Deps struct {
	Store                  *db.CoreStore
	Sink                   ports.EventSink
	Clock                  ports.Clock
	FS                     ports.LocalFS
	LocalTranscriptAllowed func(ctx context.Context, bot db.Bot, path string) bool
	HostEpoch              func(ctx context.Context, bot db.Bot) (int64, bool)
}

type Service struct{ d Deps }

func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) AfterTurnEnd(ctx context.Context, body hookrecv.HookBody, runID *string, turnID string) error {
	p, _ := body.Payload.(map[string]any)
	event, _ := p["hook_event_name"].(string)
	if !strings.EqualFold(body.Provider, "claude") || (event != "Stop" && event != "StopFailure") {
		return nil
	}
	var bot *db.Bot
	var handedOff *string
	var run *db.Run
	var stale bool
	var hostGen *int64
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, body.BotID); err != nil || bot == nil || bot.DeletedAt != nil || kinds.Harness(bot.Kind) != "claude" {
			return err
		}
		if handedOff, err = db.BotHandedOffTo(ctx, q, bot.ID); err != nil || handedOff != nil {
			return err
		}
		active, err := db.ActiveRun(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		if runID == nil {
			stale = active != nil
			return nil
		}
		if run, err = db.Fetch[db.Run](ctx, q, *runID); err != nil || run == nil {
			return err
		}
		if run.BotID != bot.ID || (active != nil && active.ID != *runID) {
			stale = true
			return nil
		}
		rows, err := q.QueryContext(ctx, sqlHostGenOfRun, *runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&hostGen)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if bot == nil || bot.DeletedAt != nil || kinds.Harness(bot.Kind) != "claude" || handedOff != nil || stale || (runID != nil && run == nil) {
		return nil
	}
	if hostGen != nil && s.d.HostEpoch != nil {
		if now, ok := s.d.HostEpoch(ctx, *bot); ok && now != *hostGen {
			return nil
		}
	}
	conv, err := db.EnsureConversationID(ctx, s.d.Store, bot.ID)
	if err != nil {
		return err
	}
	records := lcaux.AskCarried(p)
	if len(records) == 0 {
		var host string
		if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			host, err = db.BotHost(ctx, q, bot.ID)
			return err
		}); err != nil {
			return err
		}
		path, carried := p["transcript_path"].(string)
		if !carried {
			path, carried = p["transcriptPath"].(string)
		}
		if !carried && run != nil && run.TranscriptPath != nil {
			path = *run.TranscriptPath
		}
		if host == localHost && strings.TrimSpace(path) != "" && s.d.LocalTranscriptAllowed(ctx, *bot, path) {
			records = lcaux.AskFromLocalTranscript(ctx, s.d.FS, path)
		}
	}
	_, err = lcaux.RecordAskForTurn(ctx, s.d.Store, s.d.Sink, s.d.Clock, bot.ID, conv, runID, turnID, records)
	return err
}

func (s *Service) AfterFallback(ctx context.Context, botID, runID, turnID string) error {
	run := runID
	return s.AfterTurnEnd(ctx, hookrecv.HookBody{BotID: botID, Provider: "claude", Payload: map[string]any{"hook_event_name": "Stop"}, RunID: &run}, &run, turnID)
}
