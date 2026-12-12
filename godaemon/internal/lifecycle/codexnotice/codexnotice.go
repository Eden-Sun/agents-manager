package codexnotice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	Delay = 500 * time.Millisecond

	BannerNotice = "codex 畫面上有帳號安全提醒橫幅（`Press a number to choose`）。橫幅開著時打字，開頭的數字會被 codex 當成選項吃掉，" +
		"所以這則訊息沒有送出（一個字都沒打）；daemon 也不會替你按 Esc 或任何鍵。請到「終端」處理橫幅（選一個選項，或按 Esc 關掉），" +
		"關掉後排著的訊息會照常重試送出。"
	bannerAlertDetail = "codex bot `%s`（%s）畫面上有帳號安全提醒橫幅（`Press a number to choose`）：橫幅開著時打字，開頭的數字會被當成選項吃掉，daemon 已擋下派送（一個字都沒打）"
	bannerAlertAction = "請人到這顆 bot 的「終端」pane 處理橫幅（選一個選項，或按 Esc 關掉），再重送；排隊的訊息會在橫幅關掉後自動重試。daemon 不會替你按 Esc 或任何鍵。同一次橫幅只推這一則，關掉後又出現才再推。"
)

type Deps struct {
	Store        *db.CoreStore
	Clock        ports.Clock
	Locks        ports.BotLock
	Tasks        ports.BgTasks
	Lifetime     context.Context
	Insert       func(ctx context.Context, m messages.NewMessage) (db.Message, error)
	Emit         func(ctx context.Context, kind string, payload map[string]any)
	ObserveCodex func(ctx context.Context, run db.Run, screen string)
	Capture      func(ctx context.Context, bot ports.BotID, run ports.RunID) error
}

type Service struct {
	d    Deps
	mu   sync.Mutex
	open map[ports.RunID]struct{}
}

var _ delivery.CodexNotices = (*Service)(nil)

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Clock == nil || d.Locks == nil || d.Tasks == nil || d.Lifetime == nil || d.Insert == nil || d.Emit == nil || d.ObserveCodex == nil || d.Capture == nil {
		return nil, errors.New("codexnotice: missing dependency")
	}
	return &Service{d: d, open: map[ports.RunID]struct{}{}}, nil
}

func (s *Service) ScheduleCodexNoticeCapture(bot, run string) {
	s.d.Tasks.Go(s.d.Lifetime, "codex notice capture", func(ctx context.Context) {
		if err := s.d.Clock.Sleep(ctx, Delay); err != nil {
			return
		}
		guard, err := s.d.Locks.LockBot(ctx, bot)
		if err != nil {
			return
		}
		defer guard.Unlock()
		if err := s.d.Capture(ctx, bot, run); err != nil {
			slog.Debug("codex notice capture failed", "bot", bot, "run", run, "error", err)
		}
	})
}

func (s *Service) ObserveHookReview(ctx context.Context, run db.Run, screen string) {
	s.d.ObserveCodex(ctx, run, screen)
}

func (s *Service) mark(run ports.RunID, shown bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, seen := s.open[run]
	if !shown {
		delete(s.open, run)
		return false
	}
	s.open[run] = struct{}{}
	return !seen
}

func (s *Service) ObserveBanner(ctx context.Context, run db.Run, shown bool) {
	if !s.mark(run.ID, shown) {
		return
	}
	slog.Warn("codex 帳號安全提醒橫幅擋住派送，等人處理（不自動關）", "run", run.ID, "bot", run.BotID)
	s.postNotice(ctx, run)
	s.pushAlert(ctx, run)
}

func (s *Service) postNotice(ctx context.Context, run db.Run) {
	conv, err := db.EnsureConversationID(ctx, s.d.Store, run.BotID)
	if err == nil {
		_, err = s.d.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: BannerNotice, Source: "system"})
	}
	if err != nil {
		slog.Warn("could not post the codex security banner notice", "run", run.ID, "error", err)
	}
}

func (s *Service) pushAlert(ctx context.Context, run db.Run) {
	name := ""
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, run.BotID)
		if err == nil && bot != nil {
			name = bot.Name
		}
		return err
	}); err != nil {
		name = ""
	}
	subject := name
	if subject == "" {
		subject = run.BotID
	}
	key := fmt.Sprintf("ops_alert:daemon:%s:%s:%s", delivery.CodexBannerReason, run.ID, db.NewULID())
	payload := supervisorinbox.OpsAlertPayload(delivery.CodexBannerReason, subject,
		map[string]any{"bot_id": run.BotID, "bot_name": name, "run_id": run.ID},
		fmt.Sprintf(bannerAlertDetail, name, run.BotID), bannerAlertAction)
	_, pushed, err := supervisorinbox.PushOpsAlert(ctx, s.d.Store, key, &run.BotID, payload)
	if err != nil {
		slog.Warn("could not queue the codex security banner ops_alert", "run", run.ID, "error", err)
		return
	}
	if pushed {
		s.d.Emit(ctx, "supervisor_changed", map[string]any{"ops_alert": key})
	}
}
