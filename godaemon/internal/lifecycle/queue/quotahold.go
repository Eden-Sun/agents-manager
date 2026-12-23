package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	RecheckMax      = 300 * time.Second
	UnverifiedRetry = 10 * time.Second
	PersistRetry    = 5 * time.Second
	backfillRetry   = 30 * time.Second

	UnreadableHoldMax = 30 * time.Minute
	unreadableHoldWhy = "這一則等額度時記下的憑據讀不出來，等了 30 分鐘仍無法確認目標身份有沒有額度：沒有送出，已撤回。確認額度後請重送。"
)

var errHoldUnreadable = errors.New("unreadable quota hold")

type held struct {
	Identity *string `json:"identity"`
	Message  string  `json:"message"`
	Until    *string `json:"until"`
	At       string  `json:"at"`
	Bucket   *string `json:"bucket"`
	HeldAt   string  `json:"held_at"`
	Boot     string  `json:"boot"`
	Target   *string `json:"target,omitempty"`
}

func (h held) hit() quota.LimitHit {
	return quota.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
}

func (s *Service) heldJSON(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) (string, error) {
	host, err := s.botHost(ctx, bot)
	if err != nil {
		return "", err
	}
	var target *string
	if t, ok := s.d.Quota.HostTarget(ctx, host); ok {
		target = &t
	}
	return serdejson.MarshalString(held{Identity: identity, Message: hit.Message, Until: hit.Until, At: hit.At, Bucket: hit.Bucket, HeldAt: db.Now(), Boot: s.d.BootID, Target: target})
}

func (s *Service) unverified(bot db.Bot, err error) *quota.LimitHit {
	slog.Warn("cannot tell whether a queued prompt's identity has quota; holding it", "bot", bot.ID, "error", err)
	at := isoAt(s.d.Clock.Now().Add(UnverifiedRetry))
	return &quota.LimitHit{Message: fmt.Sprintf("判斷額度要的狀態讀不到（%v），先不送", err), Until: &at, At: db.Now()}
}

func (s *Service) BlockingHit(ctx context.Context, bot db.Bot, turn ports.TurnID) *quota.LimitHit {
	hit, _ := s.blockingHit(ctx, bot, turn)
	return hit
}

func (s *Service) blockingHit(ctx context.Context, bot db.Bot, turn ports.TurnID) (hit *quota.LimitHit, unreadable bool) {
	if kinds.IsAPI(bot.Kind) {
		return nil, false
	}
	if bot.Kind == muse.Kind && bot.Model != nil && muse.IsAPIModel(*bot.Model) {
		return nil, false
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return nil, false
	}
	hit, err := s.d.Quota.TryLimitHitForBot(ctx, bot)
	if err != nil {
		return s.unverified(bot, err), false
	}
	if hit != nil {
		if err := s.remember(ctx, turn, bot, *hit); err != nil {
			slog.Warn("could not persist the quota hold of a queued prompt; retrying soon", "turn", turn, "error", err)
			s.ScheduleFlushRetry(bot.ID, PersistRetry)
		} else {
			s.resolve(turn)
		}
		return hit, false
	}
	if s.afterQuotaLookup != nil {
		s.afterQuotaLookup(bot.ID)
	}
	host, err := s.botHost(ctx, bot.ID)
	if err != nil {
		return s.unverified(bot, err), false
	}
	if !s.backfilled(host) || s.isUnresolved(turn) {
		own, err := s.heldOnTurn(ctx, bot, turn)
		if errors.Is(err, errHoldUnreadable) {
			hit := s.unreadableHold(ctx, bot, turn, err)
			return hit, hit != nil
		}
		if err != nil {
			return s.unverified(bot, err), false
		}
		if own != nil {
			return own, false
		}
	}
	s.forgetHold(ctx, turn)
	return nil, false
}

func (s *Service) unreadableHold(ctx context.Context, bot db.Bot, turn ports.TurnID, err error) *quota.LimitHit {
	since, first := s.markUnresolved(turn)
	if s.d.Quota.LimitClearedSince(ctx, bot, s.started) {
		slog.Info("a queued prompt's quota hold was unreadable, but its identity has completed a turn since this daemon started; releasing it", "bot", bot.ID, "turn", turn)
		s.forgetHold(ctx, turn)
		return nil
	}
	if first {
		slog.Warn("a queued prompt carries an unreadable quota hold; holding it until its identity proves it has quota, at most the unreadable-hold limit", "bot", bot.ID, "turn", turn, "limit", UnreadableHoldMax, "error", err)
	}
	left := max(UnreadableHoldMax-s.d.Clock.Since(since), time.Second)
	at := isoAt(s.d.Clock.Now().Add(min(left, RecheckMax)))
	return &quota.LimitHit{Message: "等額度時記下的憑據讀不出來，先不送", Until: &at, At: db.Now()}
}

func (s *Service) unreadableHoldExpired(turn ports.TurnID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	since, ok := s.unresolved[turn]
	return ok && s.d.Clock.Since(since) >= UnreadableHoldMax
}

func (s *Service) heldOnTurn(ctx context.Context, bot db.Bot, turn ports.TurnID) (*quota.LimitHit, error) {
	var rows [][]sql.NullString
	if err := s.read(func(q db.CoreConn) (err error) {
		rows, err = queryStrings(ctx, q, 1, "SELECT quota_hold FROM turns WHERE id=?", turn)
		return err
	}); err != nil || len(rows) == 0 || !rows[0][0].Valid {
		return nil, err
	}
	var h held
	if err := serdejson.UnmarshalString(rows[0][0].String, &h); err != nil {
		return nil, fmt.Errorf("turn %s: %w: %w", turn, errHoldUnreadable, err)
	}
	if h.Boot == s.d.BootID {
		return nil, nil
	}
	holds, err := s.stillHolds(ctx, bot, h)
	if err != nil || !holds {
		return nil, err
	}
	hit := h.hit()
	if !quota.LimitHitBlocksModel(&hit, s.d.Quota.RunningModel(ctx, bot)) {
		return nil, nil
	}
	return &hit, nil
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *Service) stillHolds(ctx context.Context, bot db.Bot, h held) (bool, error) {
	identity, err := s.d.Quota.BillingIdentity(ctx, bot)
	if err != nil {
		return false, err
	}
	hit := h.hit()
	if !samePtr(h.Identity, identity) || quota.LimitHitExpired(&hit, s.d.Clock.Now()) {
		return false, nil
	}
	if h.Target != nil {
		host, err := s.botHost(ctx, bot.ID)
		if err != nil {
			return false, err
		}
		if now, ok := s.d.Quota.HostTarget(ctx, host); ok && now != *h.Target {
			return false, nil
		}
	}
	at, ok := rstime.ParseRFC3339(h.HeldAt)
	if !ok {
		return true, nil
	}
	secs, nanos := at.Split()
	return !s.d.Quota.LimitClearedSince(ctx, bot, time.Unix(secs, int64(nanos)).UTC()), nil
}

func (s *Service) remember(ctx context.Context, turn ports.TurnID, bot db.Bot, hit quota.LimitHit) error {
	identity, err := s.d.Quota.BillingIdentity(ctx, bot)
	if err != nil {
		return err
	}
	raw, err := s.heldJSON(ctx, bot.ID, identity, hit)
	if err != nil {
		return err
	}
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET quota_hold=? WHERE id=? AND status='queued'", raw, turn)
		return err
	})
}

func (s *Service) StampQueued(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error {
	raw, err := s.heldJSON(ctx, bot, identity, hit)
	if err != nil {
		return err
	}
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET quota_hold=? WHERE status='queued'\n"+
			"            AND conversation_id IN (SELECT id FROM conversations WHERE bot_id=?)", raw, bot)
		return err
	})
}

func (s *Service) forgetHold(ctx context.Context, turn ports.TurnID) {
	s.resolve(turn)
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE turns SET quota_hold=NULL WHERE id=? AND quota_hold IS NOT NULL", turn)
		return err
	}); err != nil {
		slog.Warn("could not clear the quota hold of a released prompt", "turn", turn, "error", err)
	}
}

func (s *Service) markUnresolved(turn ports.TurnID) (since ports.MonoTime, first bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if since, ok := s.unresolved[turn]; ok {
		return since, false
	}
	since = s.d.Clock.MonoNow()
	s.unresolved[turn] = since
	return since, true
}

func (s *Service) isUnresolved(turn ports.TurnID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.unresolved[turn]
	return ok
}

func (s *Service) resolve(turn ports.TurnID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.unresolved, turn)
}

func (s *Service) backfilled(host ports.HostID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backfills[host]
}

func (s *Service) beginBackfill(host ports.HostID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, started := s.backfills[host]; started {
		return false
	}
	s.backfills[host] = false
	return true
}

func (s *Service) finishBackfill(host ports.HostID, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok {
		s.backfills[host] = true
	} else {
		delete(s.backfills, host)
	}
}

func (s *Service) BackfillOnce(ctx context.Context, host ports.HostID) {
	if !s.beginBackfill(host) {
		return
	}
	settled := false
	defer func() {
		if !settled {
			s.finishBackfill(host, false)
			s.retryBackfill(host)
		}
	}()
	woken, err := s.backfill(ctx, host)
	settled = true
	s.finishBackfill(host, err == nil)
	if err != nil {
		slog.Warn("the quota-hold backfill could not read what it needs; queued prompts keep their own evidence until it runs again", "host", host, "error", err)
		s.retryBackfill(host)
		return
	}
	for _, bot := range woken {
		s.ScheduleFlushQueued(bot)
	}
}

func (s *Service) retryBackfill(host ports.HostID) {
	timer := s.d.Clock.NewTimer(backfillRetry)
	s.d.Tasks.Go(context.Background(), "quota-hold-backfill", func(ctx context.Context) {
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C():
			s.BackfillOnce(ctx, host)
		}
	})
}

func (s *Service) backfill(ctx context.Context, host ports.HostID) ([]ports.BotID, error) {
	var rows [][]sql.NullString
	if err := s.read(func(q db.CoreConn) (err error) {
		rows, err = queryStrings(ctx, q, 3, "SELECT c.bot_id, t.quota_hold, t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
			"          WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL")
		return err
	}); err != nil {
		return nil, err
	}
	var woken []ports.BotID
	for _, row := range rows {
		bot, err := s.bot(ctx, row[0].String)
		if err != nil {
			return nil, err
		}
		if bot == nil {
			continue
		}
		on, err := s.botHost(ctx, bot.ID)
		if err != nil {
			return nil, err
		}
		if on != host {
			continue
		}
		var h held
		if err := serdejson.UnmarshalString(row[1].String, &h); err != nil {
			slog.Error("a queued prompt carries an unreadable quota hold; it is not restored into memory", "bot", bot.ID, "turn", row[2].String, "error", err)
			s.markUnresolved(row[2].String)
			continue
		}
		woken = append(woken, bot.ID)
		if h.Boot == s.d.BootID {
			continue
		}
		holds, err := s.stillHolds(ctx, *bot, h)
		if err != nil {
			return nil, err
		}
		if !holds {
			continue
		}
		base := s.d.Quota.QuotaBaseForHost(ctx, host, bot.Kind, h.Identity)
		if s.d.Quota.RestoreLimitHit(ctx, host, base, h.hit()) {
			slog.Info("重啟回填：排著的 prompt 記下的撞限補回記憶體", "host", host, "bot", bot.ID)
		}
	}
	return woken, nil
}

func RecheckIn(at *string, now time.Time) time.Duration {
	if at == nil {
		return RecheckMax
	}
	left, ok := until(*at, now)
	if !ok {
		return RecheckMax
	}
	return min(max(left, time.Second), RecheckMax)
}

func Bounded(hit quota.LimitHit, now time.Time, maxWait time.Duration) bool {
	if hit.Until == nil {
		return false
	}
	left, ok := until(*hit.Until, now)
	return ok && left <= maxWait
}

func (s *Service) noteHeld(bot ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heldAt[bot] = s.d.Clock.MonoNow()
}

func (s *Service) RecentlyHeld(bot ports.BotID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.heldAt[bot]
	return ok && s.d.Clock.Since(at) <= RecheckMax+time.Minute
}
