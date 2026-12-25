package dangerousrm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	ClosedNote = "防誤刪確認框已經關掉（有人回答了，或 2 分鐘到了 claude 自動拒絕——拒絕的話那個 rm 沒有執行）。排著要送的訊息照常送。"

	CasStatusSQL  = "UPDATE runs SET agent_status=? WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running') AND agent_status=?"
	CurrentRunSQL = "SELECT EXISTS(SELECT 1 FROM runs WHERE id=? AND bot_id=? AND pane_id IS ? AND state IN ('starting','running'))"

	unverifiedHead = "⚠ claude 無法確認這個指令會不會誤刪檔案，停在確認框等你本人核准。\n%s\n"
	noticeHead     = "⚠ claude 要執行危險的 %s，停在防誤刪確認框等你本人核准。\n%s\n目標：%s\n"
	noTarget       = "（畫面上沒寫）"
	noticeTail     = "daemon 不會替你按，也不會把訊息打進框裡（送出會回 409，排隊的等框關掉再送）。" +
		"要做就到「終端」選 1. Yes；不要就選 2. No 或按 Esc。" +
		"約 2 分鐘沒人回答，claude 會自動拒絕：這個指令不會執行，回合照常往下走。"
)

var ErrMissingDeps = errors.New("dangerousrm: missing deps")

type Messages interface {
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type Flusher interface {
	ScheduleFlushQueued(bot ports.BotID)
}

type Deps struct {
	Store    *db.CoreStore
	Messages Messages
	Status   StatusEmitter
	Flush    Flusher
	Auto     func(runID string, rm tuiprompts.DangerousRm) bool
}

type episode struct {
	warning    string
	command    string
	forcedFrom *string
	closing    bool
}

type Service struct {
	d    Deps
	mu   sync.Mutex
	open map[string]*episode
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Messages == nil || d.Status == nil || d.Flush == nil {
		return nil, ErrMissingDeps
	}
	return &Service{d: d, open: map[string]*episode{}}, nil
}

func (s *Service) IsOpen(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.open[runID]
	return ok
}

func (s *Service) OnHerdrStatus(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ep := s.open[runID]; ep != nil {
		ep.forcedFrom = nil
	}
}

func Notice(rm tuiprompts.DangerousRm) string {
	target := rm.Target
	if target == "" {
		target = noTarget
	}
	tool := "rm"
	if rm.Rmdir {
		tool = "rmdir"
	}
	out := fmt.Sprintf(noticeHead, tool, rm.Warning, target)
	if rm.Unverified {
		out = fmt.Sprintf(unverifiedHead, rm.Warning)
	}
	if rm.Command != "" {
		fence := lcaux.FenceFor(rm.Command)
		out += fmt.Sprintf("指令：\n%stext\n%s\n%s\n", fence, rm.Command, fence)
	}
	return out + noticeTail
}

func (s *Service) post(ctx context.Context, run db.Run, text string) error {
	conv, err := db.EnsureConversationID(ctx, s.d.Store, run.BotID)
	if err != nil {
		return err
	}
	_, err = s.d.Messages.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: text, Source: "system"})
	return err
}

func (s *Service) NotifyOnce(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm) bool {
	s.mu.Lock()
	prev := s.open[run.ID]
	if prev == nil && s.d.Auto != nil && s.d.Auto(run.ID, rm) {
		s.mu.Unlock()
		return false
	}
	if prev != nil && prev.warning == rm.Warning && prev.command == rm.Command {
		s.mu.Unlock()
		return false
	}
	next := &episode{warning: rm.Warning, command: rm.Command}
	if prev != nil {
		next.forcedFrom = prev.forcedFrom
	}
	s.open[run.ID] = next
	s.mu.Unlock()
	slog.Warn("claude 停在 Dangerous rm 確認框，等使用者本人核准（不自動按）", "run", run.ID, "bot", run.BotID, "target", rm.Target)
	if err := s.post(ctx, run, Notice(rm)); err != nil {
		slog.Warn("could not post the dangerous-rm notice", "run", run.ID, "error", err)
	}
	return true
}

func (s *Service) ForgetEnded(ctx context.Context, active []db.Run) {
	live := map[string]struct{}{}
	for _, r := range active {
		live[r.ID] = struct{}{}
	}
	s.mu.Lock()
	var candidates []string
	for id := range s.open {
		if _, ok := live[id]; !ok {
			candidates = append(candidates, id)
		}
	}
	s.mu.Unlock()
	for _, id := range candidates {
		var run *db.Run
		if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
			run, err = db.Fetch[db.Run](ctx, q, id)
			return err
		}); err != nil {
			continue
		}
		if run != nil && (run.State == "starting" || run.State == "running" || run.State == "stopping") {
			continue
		}
		s.forget(id)
	}
}

func (s *Service) forget(runID string) {
	s.mu.Lock()
	delete(s.open, runID)
	s.mu.Unlock()
}

func (s *Service) casStatus(ctx context.Context, run db.Run, expected, next string) (bool, error) {
	ok := false
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, CasStatusSQL, next, run.ID, run.BotID, run.PaneID, expected)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok && err == nil, err
}

func (s *Service) isCurrent(ctx context.Context, run db.Run) (bool, error) {
	current := false
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, CurrentRunSQL, run.ID, run.BotID, run.PaneID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&current)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return current, err
}

func (s *Service) ObserveScreen(ctx context.Context, run db.Run, screen string) {
	if rm, ok := tuiprompts.DangerousRmPrompt(screen); ok {
		if !s.IsOpen(run.ID) && s.d.Auto != nil && s.d.Auto(run.ID, rm) {
			return
		}
		s.opened(ctx, run, rm)
		return
	}
	s.closed(ctx, run)
}

func (s *Service) opened(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm) {
	if run.AgentStatus == "blocked" {
		if ok, _ := s.casStatus(ctx, run, "blocked", "blocked"); ok {
			s.NotifyOnce(ctx, run, rm)
		}
		return
	}
	prev := run.AgentStatus
	if ok, _ := s.casStatus(ctx, run, prev, "blocked"); !ok {
		return
	}
	s.NotifyOnce(ctx, run, rm)
	s.mu.Lock()
	if ep := s.open[run.ID]; ep != nil && ep.forcedFrom == nil {
		ep.forcedFrom = &prev
	}
	s.mu.Unlock()
	s.d.Status.EmitBotStatus(ctx, ports.BotID(run.BotID))
}

func (s *Service) closed(ctx context.Context, run db.Run) {
	s.mu.Lock()
	ep := s.open[run.ID]
	if ep == nil || ep.closing {
		s.mu.Unlock()
		return
	}
	ep.closing = true
	forcedFrom := ep.forcedFrom
	s.mu.Unlock()

	resolved, statusChanged := false, false
	if forcedFrom != nil {
		restored, err := s.casStatus(ctx, run, "blocked", *forcedFrom)
		switch {
		case err != nil:
			slog.Warn("could not restore synthetic Dangerous rm blocked status", "run", run.ID, "error", err)
		case restored:
			resolved, statusChanged = true, true
		default:
			current, err := s.isCurrent(ctx, run)
			if err != nil {
				slog.Warn("could not verify current Dangerous rm run", "run", run.ID, "error", err)
			} else if !current {
				s.forget(run.ID)
				return
			} else {
				resolved = true
			}
		}
	} else {
		if current, err := s.isCurrent(ctx, run); err != nil || !current {
			s.forget(run.ID)
			return
		}
		resolved = true
	}
	if !resolved {
		s.mu.Lock()
		if ep := s.open[run.ID]; ep != nil {
			ep.closing = false
		}
		s.mu.Unlock()
		return
	}
	s.forget(run.ID)
	slog.Info("Dangerous rm 確認框關掉了（回答或自動拒絕）", "run", run.ID, "bot", run.BotID)
	if err := s.post(ctx, run, ClosedNote); err != nil {
		slog.Warn("could not post the dangerous-rm closed note", "run", run.ID, "error", err)
	}
	if statusChanged {
		s.d.Status.EmitBotStatus(ctx, ports.BotID(run.BotID))
	}
	s.d.Flush.ScheduleFlushQueued(ports.BotID(run.BotID))
}
