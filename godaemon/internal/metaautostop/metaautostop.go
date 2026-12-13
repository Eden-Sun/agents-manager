package metaautostop

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const LoopName = "meta-api-autostop"

const tickEvery = 15 * time.Second

type RunningBot struct {
	ID           ports.BotID
	Name         string
	Kind         string
	Model        *string
	RuntimeModel *string
	LaunchModel  *string
	Stale        bool
	State        string
}

type Deps struct {
	Store       *db.CoreStore
	Config      ports.ConfigReader
	Clock       ports.Clock
	ListRunning func(ctx context.Context) ([]RunningBot, error)
	Stop        func(ctx context.Context, botID ports.BotID) error
	Notify      func(ctx context.Context, stopAt string, stopped []RunningBot) error
}

type Service struct {
	d        Deps
	mu       sync.Mutex
	notified string
}

var ErrMissingDeps = errors.New("metaautostop: Deps missing")

func New(d Deps) (*Service, error) {
	if d.Config == nil || d.Clock == nil || d.Stop == nil {
		return nil, ErrMissingDeps
	}
	if d.ListRunning == nil {
		if d.Store == nil {
			return nil, ErrMissingDeps
		}
		d.ListRunning = func(ctx context.Context) ([]RunningBot, error) {
			return ListRunningBots(ctx, d.Store)
		}
	}
	if d.Notify == nil {
		if d.Store == nil {
			return nil, ErrMissingDeps
		}
		d.Notify = func(ctx context.Context, stopAt string, stopped []RunningBot) error {
			return NotifyStopped(ctx, d.Store, stopAt, stopped)
		}
	}
	return &Service{d: d}, nil
}

func (s *Service) Run(ctx context.Context) {
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.d.Clock.After(tickEvery):
			s.Tick(ctx)
		}
	}
}

func (s *Service) Tick(ctx context.Context) {
	snap, err := s.d.Config.Snapshot(ctx)
	if err != nil {
		slog.Warn("metaautostop: 讀不到設定，略過這一輪", "error", err)
		return
	}
	due, _, atText := muse.AutoStopDue(snap.MuseAPI, s.d.Clock.Now())
	if !due {
		s.mu.Lock()
		s.notified = ""
		s.mu.Unlock()
		return
	}

	bots, err := s.d.ListRunning(ctx)
	if err != nil {
		slog.Warn("metaautostop: 列不出 live 的 bot，略過這一輪", "error", err)
		return
	}
	var stopped []RunningBot
	failed := false
	seen := map[ports.BotID]bool{}
	for _, bot := range bots {
		if seen[bot.ID] {
			continue
		}
		seen[bot.ID] = true
		if !muse.RunOnMetaAPI(bot.Kind, bot.Model, bot.LaunchModel, bot.RuntimeModel, bot.Stale) {
			continue
		}
		if err := s.d.Stop(ctx, bot.ID); err != nil {
			failed = true
			slog.Warn("metaautostop: 停 bot 失敗", "bot", bot.ID, "error", err)
			continue
		}
		stopped = append(stopped, bot)
		slog.Info("metaautostop: Meta API 免費期到期，已停止 bot", "bot", bot.ID, "name", bot.Name, "stop_at", atText, "state", bot.State)
	}
	if failed {
		return
	}
	s.mu.Lock()
	already := s.notified == atText
	s.mu.Unlock()
	if already {
		return
	}
	if err := s.d.Notify(ctx, atText, stopped); err != nil {
		slog.Warn("metaautostop: 到期通知送不出，下一輪重試", "error", err)
		return
	}
	s.mu.Lock()
	s.notified = atText
	s.mu.Unlock()
}

func ListRunningBots(ctx context.Context, s *db.CoreStore) ([]RunningBot, error) {
	var out []RunningBot
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT b.id, b.name, b.kind, b.model, b.effort, b.fast, b.persona, b.args_json, b.identity, b.env_json, b.inject_hooks, b.auto_approve,
			r.state, r.runtime_model, r.launch_model, r.launch_rev, r.live_rev FROM bots b
			JOIN runs r ON r.bot_id = b.id AND r.state IN ('starting','running','stopping')
			WHERE b.deleted_at IS NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var bot RunningBot
			var dbBot db.Bot
			var launchRev, liveRev *string
			if err := rows.Scan(&bot.ID, &bot.Name, &bot.Kind, &bot.Model, &dbBot.Effort, &dbBot.Fast, &dbBot.Persona, &dbBot.ArgsJSON, &dbBot.Identity, &dbBot.EnvJSON, &dbBot.InjectHooks, &dbBot.AutoApprove, &bot.State, &bot.RuntimeModel, &bot.LaunchModel, &launchRev, &liveRev); err != nil {
				return err
			}
			dbBot.ID = string(bot.ID)
			dbBot.Kind = bot.Kind
			dbBot.Model = bot.Model
			bot.Stale = launchRev != nil && *launchRev != launchrev.Of(dbBot)
			out = append(out, bot)
		}
		return rows.Err()
	})
	return out, err
}

func NotifyStopped(ctx context.Context, s *db.CoreStore, stopAt string, stopped []RunningBot) error {
	names := make([]any, 0, len(stopped))
	list := make([]string, 0, len(stopped))
	for _, bot := range stopped {
		names = append(names, map[string]any{"bot_id": string(bot.ID), "name": bot.Name})
		list = append(list, bot.Name)
	}
	detail := "Meta API 免費期已結束，已停止所有走 Meta API 的 bot；之後的呼叫會被計費所以拒絕啟動與送出，排隊訊息保留。取消勾選「免費期結束自動停止」或把時間往後改即可再啟動。"
	if len(list) > 0 {
		detail += "已停止：" + joinNames(list) + "。"
	}
	payload := supervisorinbox.OpsAlertPayload("muse_api_auto_stop", stopAt, map[string]any{"stop_at": stopAt, "bots": names}, detail, "到設定頁「Meta API」調整，或等續費後取消自動停止。")
	_, _, err := supervisorinbox.PushOpsAlert(ctx, s, AlertKey(stopAt), nil, payload)
	return err
}

func AlertKey(stopAt string) string {
	return "ops_alert:daemon:muse_api_auto_stop:" + stopAt
}

func joinNames(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += "、"
		}
		out += n
	}
	return out
}
