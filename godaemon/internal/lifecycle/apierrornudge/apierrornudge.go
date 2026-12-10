package apierrornudge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnerror"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	CRIDPrefix = "api-error-nudge:"
	Wait       = 30 * time.Second

	sqlVerdict = `SELECT (SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND status = 'queued'),
                (SELECT id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1)`
)

var CaptureDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

func nudgeText(reason string) string {
	return fmt.Sprintf("[來自 AG Man daemon] 上一輪回應被 API 斷線截斷（%s）。請先確認最後一個工具的實際結果，再接著把原本的工作做完；如果已經做完，簡短回報即可。", reason)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func hasCode(s, code string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], code)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(code)
		if (i == 0 || !isDigit(s[i-1])) && (end == len(s) || !isDigit(s[end])) {
			return true
		}
		from = i + 1
	}
}

func IsTransient(line string) bool {
	l := strings.ToLower(line)
	if classify.KindOf(line) != "api_error" || classify.IsQuotaLimit(line) {
		return false
	}
	if strings.Contains(l, "資安過濾") || strings.Contains(l, "can’t be shown") || strings.Contains(l, "can't be shown") {
		return false
	}
	for _, k := range []string{"invalid_request", "authentication", "permission", "unauthorized", "forbidden", "not_found", "rate limit", "rate_limit", "quota", "credit balance"} {
		if strings.Contains(l, k) {
			return false
		}
	}
	for c := 400; c < 500; c++ {
		if hasCode(l, strconv.Itoa(c)) {
			return false
		}
	}
	for _, k := range []string{"connection lost", "connection error", "overloaded", "econnreset", "timeout", "timed out", "socket hang up", "etimedout"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	for _, c := range []string{"529", "500", "502", "503", "504"} {
		if hasCode(l, c) {
			return true
		}
	}
	return false
}

func summary(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		return r == '⏺' || r == '●' || r == '•' || r == '■' || r == claude.NoticeMark
	})
	r := []rune(strings.TrimSpace(s))
	if len(r) > 80 {
		r = r[:80]
	}
	return strings.TrimSpace(string(r))
}

type armed struct {
	runID  string
	turnID string
	reason string
	at     time.Time
}

type Deps struct {
	Store      *db.CoreStore
	Clock      ports.Clock
	Locks      ports.BotLock
	Tasks      ports.BgTasks
	Capture    func(ctx context.Context, botID, runID string) (bool, error)
	HoldOf     func(bot ports.BotID) (time.Time, bool)
	QueueNudge func(ctx context.Context, conv, bot, text, crid, from string) (string, error)
	Flush      func(bot ports.BotID)
}

type Service struct {
	d       Deps
	mu      sync.Mutex
	armed   map[string]armed
	handled map[string]string
	pending map[string]string
}

func New(d Deps) *Service {
	return &Service{d: d, armed: map[string]armed{}, handled: map[string]string{}, pending: map[string]string{}}
}

func (s *Service) RetainBots(live []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range []map[string]string{s.handled, s.pending} {
		for id := range m {
			if !slices.Contains(live, id) {
				delete(m, id)
			}
		}
	}
	for id := range s.armed {
		if !slices.Contains(live, id) {
			delete(s.armed, id)
		}
	}
}

func (s *Service) AfterAPIStopFailure(bot ports.BotID, run ports.RunID) {
	s.mu.Lock()
	s.pending[string(bot)] = string(run)
	s.mu.Unlock()
	s.d.Tasks.Go(context.Background(), "api-error-nudge-capture", func(ctx context.Context) {
		s.CaptureAfterStopFailure(ctx, string(bot), string(run), CaptureDelays)
	})
}

func (s *Service) PendingCapture(botID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.pending[botID]
	return run, ok
}

func (s *Service) pendingIs(botID, runID string) bool {
	run, ok := s.PendingCapture(botID)
	return ok && run == runID
}

func (s *Service) CaptureAfterStopFailure(ctx context.Context, botID, runID string, delays []time.Duration) bool {
	for _, delay := range delays {
		if err := s.d.Clock.Sleep(ctx, delay); err != nil {
			return false
		}
		done, captured := s.captureOnce(ctx, botID, runID)
		if done {
			return captured
		}
	}
	s.mu.Lock()
	if s.pending[botID] == runID {
		delete(s.pending, botID)
	}
	s.mu.Unlock()
	slog.Info("StopFailure left no API error line on screen; no continue nudge", "bot", botID, "run", runID)
	return false
}

func (s *Service) captureOnce(ctx context.Context, botID, runID string) (done, captured bool) {
	guard, err := s.d.Locks.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return true, false
	}
	defer guard.Unlock()
	if !s.pendingIs(botID, runID) {
		return true, false
	}
	ok, err := s.d.Capture(ctx, botID, runID)
	if err != nil {
		slog.Debug("turn error capture after StopFailure failed", "bot", botID, "run", runID, "error", err)
		return false, false
	}
	if !ok {
		return false, false
	}
	s.mu.Lock()
	delete(s.pending, botID)
	s.mu.Unlock()
	s.Arm(ctx, botID, runID)
	return true, true
}

func (s *Service) Arm(ctx context.Context, botID, runID string) {
	var bot *db.Bot
	var run *db.Run
	var turn *turnerror.LastTurn
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil || bot.Kind != "claude" {
			return err
		}
		if run, err = db.Fetch[db.Run](ctx, q, runID); err != nil || run == nil {
			return err
		}
		turn, err = turnerror.LastTurnOfRun(ctx, q, runID)
		return err
	}); err != nil || bot == nil || bot.Kind != "claude" || run == nil || turn == nil {
		return
	}
	if run.TurnError == nil || !IsTransient(*run.TurnError) {
		return
	}
	line := *run.TurnError
	s.mu.Lock()
	if s.handled[botID] == turn.ID {
		s.mu.Unlock()
		return
	}
	s.handled[botID] = turn.ID
	if turn.ClientRequestID != nil && strings.HasPrefix(*turn.ClientRequestID, CRIDPrefix) {
		s.mu.Unlock()
		slog.Info("the nudge itself was cut short by an API error; not nudging again", "bot", bot.Name, "run", runID, "turn", turn.ID)
		return
	}
	s.armed[botID] = armed{runID: runID, turnID: turn.ID, reason: summary(line), at: s.d.Clock.Now()}
	s.mu.Unlock()
	slog.Info("transient API error; a continue nudge follows if the bot sits idle", "bot", bot.Name, "run", runID, "turn", turn.ID, "error", line)
	s.schedule(botID, turn.ID)
}

func (s *Service) schedule(botID, turnID string) {
	s.d.Tasks.Go(context.Background(), "api-error-nudge-check", func(ctx context.Context) {
		if err := s.d.Clock.Sleep(ctx, Wait); err != nil {
			return
		}
		guard, err := s.d.Locks.LockBot(ctx, ports.BotID(botID))
		if err != nil {
			return
		}
		defer guard.Unlock()
		s.mu.Lock()
		a, ok := s.armed[botID]
		s.mu.Unlock()
		if ok && a.turnID == turnID {
			s.Check(ctx, botID)
		}
	})
}

func (s *Service) verdict(ctx context.Context, botID string, a armed) error {
	var run *db.Run
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil || run == nil {
		return errors.New("no active run")
	}
	if run.ID != a.runID || run.State != "running" {
		return errors.New("the run changed")
	}
	if run.AgentStatus != "idle" {
		return errors.New("the bot is not idle")
	}
	if run.TurnError == nil || strings.TrimSpace(*run.TurnError) == "" {
		return errors.New("the error was cleared (a new turn started)")
	}
	if at, ok := s.d.HoldOf(ports.BotID(botID)); ok && !at.Before(a.at) {
		return errors.New("the user interrupted")
	}
	var inFlight *db.Turn
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		inFlight, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	}); err != nil {
		return errors.New("db error")
	}
	if inFlight != nil {
		return errors.New("a turn is in flight")
	}
	conv, err := db.EnsureConversationID(ctx, s.d.Store, botID)
	if err != nil {
		return errors.New("db error")
	}
	var queued int64
	var last *string
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlVerdict, conv, run.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return errors.New("no row")
		}
		return rows.Scan(&queued, &last)
	}); err != nil {
		return errors.New("db error")
	}
	if queued > 0 {
		return errors.New("a prompt is queued")
	}
	if last == nil || *last != a.turnID {
		return errors.New("a new turn was sent meanwhile")
	}
	return nil
}

func (s *Service) Cancel(botID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.armed, botID)
}

func (s *Service) Check(ctx context.Context, botID string) bool {
	s.mu.Lock()
	a, ok := s.armed[botID]
	delete(s.armed, botID)
	s.mu.Unlock()
	if !ok {
		return false
	}
	if why := s.verdict(ctx, botID, a); why != nil {
		slog.Info("api error nudge cancelled", "bot", botID, "run", a.runID, "why", why.Error())
		return false
	}
	conv, err := db.EnsureConversationID(ctx, s.d.Store, botID)
	if err != nil {
		return false
	}
	turn, err := s.d.QueueNudge(ctx, conv, botID, nudgeText(a.reason), CRIDPrefix+a.turnID, agentrelay.DaemonSender)
	if err != nil {
		slog.Info("api error nudge not queued", "bot", botID, "run", a.runID, "error", err)
		return false
	}
	slog.Info("queued a continue nudge after a transient API error", "bot", botID, "run", a.runID, "turn", turn)
	s.d.Flush(ports.BotID(botID))
	return true
}
