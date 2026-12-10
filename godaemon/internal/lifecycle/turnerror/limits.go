package turnerror

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const owedRetryBackoff = 5 * time.Second

type AgyPool int

const (
	AgyPoolGemini AgyPool = iota
	AgyPoolClaudeGPT
)

func (p AgyPool) bucket() string {
	if p == AgyPoolClaudeGPT {
		return quota.AgyClaudeGPTBucket
	}
	return quota.AgyGeminiBucket
}

type bannerKind int

const (
	bannerClaude bannerKind = iota
	bannerAgy
	bannerCodex
	bannerGrok
)

type banner struct {
	kind   bannerKind
	pool   AgyPool
	until  *string
	bucket *string
	hours  int64
}

type mark struct {
	banner   banner
	identity *string
	line     string
	at       string
	nextTry  *time.Time
}

func ptr(s string, ok bool) *string {
	if !ok {
		return nil
	}
	return &s
}

func sameIdentity(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (m mark) hit() quota.LimitHit {
	switch m.banner.kind {
	case bannerAgy:
		until := ptr(classify.AgyResetUntil(m.line, m.at))
		if until == nil {
			until = ptr(classify.FallbackUntil("individual quota reached", m.at))
		}
		bucket := m.banner.pool.bucket()
		return quota.LimitHit{Message: m.line, Until: until, At: m.at, Bucket: &bucket}
	case bannerCodex:
		return quota.LimitHit{Message: m.line, Until: m.banner.until, At: m.at}
	case bannerGrok:
		var until *string
		if at, ok := rstime.ParseRFC3339(m.at); ok {
			u := at.Add(time.Duration(m.banner.hours) * time.Hour).ISOMillis()
			until = &u
		}
		return quota.LimitHit{Message: m.line, Until: until, At: m.at, Bucket: m.banner.bucket}
	case bannerClaude:
		lower := classify.ASCIILower(m.line)
		return quota.LimitHit{Message: m.line, Until: ptr(classify.FallbackUntil(lower, m.at)), At: m.at, Bucket: ptr(classify.BannerBucket(m.line))}
	}
	return quota.LimitHit{Message: m.line, At: m.at}
}

func portHit(h quota.LimitHit) *ports.LimitHit {
	return &ports.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
}

func daemonHit(h *ports.LimitHit) quota.LimitHit {
	return quota.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
}

func (s *Service) expired(h quota.LimitHit) bool { return quota.LimitHitExpired(&h, s.d.Now()) }

func newSnapshot(host, source string, account *string) ports.QuotaSnapshot {
	return ports.QuotaSnapshot{UpdatedAt: db.Now(), Source: source, Account: account, Host: host}
}

func (s *Service) MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if bot.Kind != "claude" {
		return nil
	}
	identity, err := s.d.BillingIdentity(ctx, bot)
	if err != nil {
		return err
	}
	if s.claudeFiveHourExempt(ctx, bot.ID, identity, line) {
		slog.Info("5-hour limit banner on an identity without a 5-hour window; not recorded", "bot", bot.ID, "line", line)
		return nil
	}
	fresh := s.ClaudeHitIsFresh(ctx, bot.ID, identity, line)
	hit, err := s.markLimitHit(ctx, bot, line, banner{kind: bannerClaude})
	if err != nil {
		return err
	}
	if fresh {
		s.d.ClaudeLimitRecorded(ctx, bot, hit)
	}
	return nil
}

func (s *Service) claudeKey(ctx context.Context, botID string, identity *string) (ports.QuotaKey, bool) {
	host, err := s.botHost(ctx, botID)
	if err != nil {
		return "", false
	}
	key, err := s.d.Quota.ResolveKey(ctx, host, "claude", identity)
	return key, err == nil
}

func (s *Service) claudeFiveHourExempt(ctx context.Context, botID string, identity *string, line string) bool {
	if bucket, ok := classify.BannerBucket(line); !ok || bucket != "five_hour" {
		return false
	}
	key, ok := s.claudeKey(ctx, botID, identity)
	return ok && s.d.NoFiveHour(string(key))
}

func (s *Service) ClaudeHitIsFresh(ctx context.Context, botID string, identity *string, line string) bool {
	key, ok := s.claudeKey(ctx, botID, identity)
	if !ok {
		return false
	}
	snapshot, err := s.d.Quota.Snapshot(ctx, key)
	if err != nil {
		return false
	}
	if snapshot == nil || snapshot.LimitHit == nil {
		return true
	}
	previous := daemonHit(snapshot.LimitHit)
	return previous.Message != line || s.expired(previous)
}

func (s *Service) MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if bot.Kind != "agy" {
		return nil
	}
	_, err := s.markLimitHit(ctx, bot, line, banner{kind: bannerAgy, pool: s.agyPool(ctx, bot, line)})
	return err
}

func (s *Service) agyPool(ctx context.Context, bot db.Bot, line string) AgyPool {
	model := bot.Model
	if run, err := s.activeRun(ctx, bot.ID); err == nil && run != nil && run.RuntimeModel != nil {
		model = run.RuntimeModel
	}
	if model != nil {
		if quota.IsClaudeGPTModel(*model) {
			return AgyPoolClaudeGPT
		}
		return AgyPoolGemini
	}
	lower := classify.ASCIILower(line)
	if strings.Contains(lower, "claude") || strings.Contains(lower, "gpt") {
		return AgyPoolClaudeGPT
	}
	return AgyPoolGemini
}

func (s *Service) MarkCodexLimitHit(ctx context.Context, bot db.Bot, notice string) error {
	switch bot.Kind {
	case "codex":
		_, err := s.markLimitHit(ctx, bot, notice, banner{kind: bannerCodex, until: s.codexBannerUntil(ctx, bot, notice)})
		return err
	case "grok":
		window, hours := screen.GrokLimitWindow(notice)
		b := banner{kind: bannerGrok, hours: hours}
		if window != "" {
			b.bucket = &window
		}
		_, err := s.markLimitHit(ctx, bot, notice, b)
		return err
	}
	return nil
}

func (s *Service) codexBannerUntil(ctx context.Context, bot db.Bot, notice string) *string {
	if !strings.Contains(classify.ASCIILower(notice), "try again at") {
		return nil
	}
	host, err := s.botHost(ctx, bot.ID)
	if err == nil && host == hosts.LocalHost {
		return ptr(screen.ParseCodexTryAgain(notice))
	}
	if err == nil {
		if offset, ok := s.d.HostUTCOffset(ctx, host); ok {
			if until, ok := screen.ParseCodexTryAgainOffset(notice, offset); ok {
				return &until
			}
		}
	}
	if until := s.d.NextReset(ctx, bot); until != nil {
		return until
	}
	fallback := db.IsoIn(5 * 3600)
	return &fallback
}

func (s *Service) markLimitHit(ctx context.Context, bot db.Bot, line string, b banner) (quota.LimitHit, error) {
	identity, err := s.d.BillingIdentity(ctx, bot)
	if err != nil {
		return quota.LimitHit{}, err
	}
	at := db.Now()
	if m, ok := s.owedMark(bot.ID); ok && sameIdentity(m.identity, identity) && m.line == line {
		b, at = m.banner, m.at
	}
	m := mark{banner: b, identity: identity, line: line, at: at}
	hit, err := s.record(ctx, bot.ID, m)
	if err != nil {
		slog.Warn("a quota limit hit could not be recorded; it is owed and holds this bot", "bot", bot.ID, "error", err, "line", line)
		s.owe(bot.ID, m)
		return quota.LimitHit{}, err
	}
	s.settled(bot.ID, m)
	return hit, nil
}

func (s *Service) record(ctx context.Context, botID string, m mark) (quota.LimitHit, error) {
	host, err := s.botHost(ctx, botID)
	if err != nil {
		return quota.LimitHit{}, err
	}
	var hit quota.LimitHit
	switch m.banner.kind {
	case bannerAgy:
		hit, err = s.recordAgy(ctx, host, m)
	case bannerCodex:
		hit, err = s.recordCodex(ctx, host, m)
	case bannerGrok:
		hit, err = s.recordGrok(ctx, host, m)
	case bannerClaude:
		hit, err = s.recordClaude(ctx, host, m)
	}
	if err != nil {
		return quota.LimitHit{}, err
	}
	if err := s.d.Stamp(ctx, ports.BotID(botID), m.identity, hit); err != nil {
		return quota.LimitHit{}, err
	}
	return hit, nil
}

func (s *Service) load(ctx context.Context, host, kind string, identity *string) (ports.QuotaKey, *ports.QuotaSnapshot, error) {
	key, err := s.d.Quota.ResolveKey(ctx, host, kind, identity)
	if err != nil {
		return "", nil, err
	}
	previous, err := s.d.Quota.Snapshot(ctx, key)
	return key, previous, err
}

func (s *Service) store(ctx context.Context, key ports.QuotaKey, q ports.QuotaSnapshot, hit quota.LimitHit) error {
	q.LimitHit = portHit(hit)
	q.UpdatedAt = db.Now()
	return s.d.Quota.StoreSnapshot(ctx, key, q)
}

func after(a, b string) bool {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	return okA && okB && ta.Compare(tb) > 0
}

func saturatePoolWindow(w **ports.Window, at string, until *string, keepReadingReset bool) {
	if *w == nil {
		*w = &ports.Window{UsedPct: 100, ResetsAt: until}
		return
	}
	(*w).UsedPct = 100
	(*w).ObservedAt = &at
	if !keepReadingReset {
		(*w).ResetsAt = until
	}
}

func (s *Service) recordAgy(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, previous, err := s.load(ctx, host, "agy", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	if previous != nil && previous.LimitHit != nil {
		if old := daemonHit(previous.LimitHit); !s.expired(old) && old.Message == hit.Message {
			return old, nil
		}
	}
	var readingReset *string
	if previous != nil {
		w := previous.FiveHour
		if m.banner.pool == AgyPoolClaudeGPT {
			w = previous.ClaudeGPTFiveHour
		}
		if w != nil && w.ResetsAt != nil && after(*w.ResetsAt, m.at) {
			reset := *w.ResetsAt
			readingReset = &reset
		}
	}
	if readingReset != nil {
		hit.Until = readingReset
	}
	q := newSnapshot(host, "agy-limit-hit", m.identity)
	if previous != nil {
		q = *previous
	}
	if m.banner.pool == AgyPoolClaudeGPT {
		saturatePoolWindow(&q.ClaudeGPTFiveHour, m.at, hit.Until, readingReset != nil)
	} else {
		saturatePoolWindow(&q.FiveHour, m.at, hit.Until, readingReset != nil)
	}
	return hit, s.store(ctx, key, q, hit)
}

func (s *Service) recordClaude(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, previous, err := s.load(ctx, host, "claude", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	q := newSnapshot(host, "claude-limit-hit", m.identity)
	if previous != nil {
		q = *previous
	}
	lower := classify.ASCIILower(m.line)
	until := ptr(classify.SaturateBucket(&q, lower, m.at))
	if until == nil {
		until = ptr(classify.FallbackUntil(lower, m.at))
	}
	hit := quota.LimitHit{Message: m.line, Until: until, At: m.at, Bucket: ptr(classify.BannerBucket(m.line))}
	return hit, s.store(ctx, key, q, hit)
}

func (s *Service) recordCodex(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, previous, err := s.load(ctx, host, "codex", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	q := newSnapshot(host, "codex-limit-hit", nil)
	if previous != nil {
		q = *previous
	}
	if q.LimitHit != nil && q.LimitHit.Message == hit.Message && !s.expired(daemonHit(q.LimitHit)) {
		return daemonHit(q.LimitHit), nil
	}
	switch {
	case q.FiveHour != nil:
		q.FiveHour.UsedPct = 100
	case q.SevenDay != nil:
		q.SevenDay.UsedPct = 100
	default:
		q.FiveHour = &ports.Window{UsedPct: 100}
	}
	q.Source = "codex-limit-hit"
	return hit, s.store(ctx, key, q, hit)
}

func (s *Service) recordGrok(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, previous, err := s.load(ctx, host, "grok", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	if previous != nil && previous.LimitHit != nil {
		if old := daemonHit(previous.LimitHit); !s.expired(old) {
			later := false
			switch {
			case hit.Until != nil && old.Until != nil:
				later = after(*hit.Until, *old.Until)
			case hit.Until == nil && old.Until != nil:
				later = true
			}
			if old.Message == hit.Message || !later {
				return old, nil
			}
		}
	}
	q := newSnapshot(host, "grok-limit-hit", m.identity)
	if previous != nil {
		q = *previous
	}
	full := func(w **ports.Window) {
		if *w == nil {
			*w = &ports.Window{UsedPct: 100}
			return
		}
		(*w).UsedPct = 100
	}
	if hit.Bucket != nil {
		switch *hit.Bucket {
		case "seven_day":
			full(&q.SevenDay)
		case "five_hour":
			full(&q.FiveHour)
		}
	}
	return hit, s.store(ctx, key, q, hit)
}

func (s *Service) owedMark(botID string) (mark, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.owed[botID]
	return m, ok
}

func (s *Service) owe(botID string, m mark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed[botID] = m
}

func (s *Service) backOff(botID string, failed mark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.owed[botID]; ok && sameIdentity(x.identity, failed.identity) && x.at == failed.at {
		next := s.d.Now().Add(owedRetryBackoff)
		x.nextTry = &next
		s.owed[botID] = x
	}
}

func (s *Service) settled(botID string, recorded mark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.owed[botID]; ok && sameIdentity(x.identity, recorded.identity) && x.at <= recorded.at {
		delete(s.owed, botID)
	}
}

func (s *Service) OwesLimitHit(botID string) bool {
	_, ok := s.owedMark(botID)
	return ok
}

func (s *Service) OwedLimitHit(ctx context.Context, bot db.Bot, identity *string) *quota.LimitHit {
	return s.owedLimitHit(ctx, bot, identity, false)
}

func (s *Service) OwedLimitHitThrottled(ctx context.Context, bot db.Bot, identity *string) *quota.LimitHit {
	return s.owedLimitHit(ctx, bot, identity, true)
}

func (s *Service) owedLimitHit(ctx context.Context, bot db.Bot, identity *string, throttle bool) *quota.LimitHit {
	m, ok := s.owedMark(bot.ID)
	if !ok {
		return nil
	}
	hit := m.hit()
	if s.expired(hit) {
		s.settled(bot.ID, m)
		return nil
	}
	if !(throttle && m.nextTry != nil && s.d.Now().Before(*m.nextTry)) {
		if _, err := s.record(ctx, bot.ID, m); err == nil {
			slog.Info("an owed quota limit hit is now recorded", "bot", bot.ID)
			s.settled(bot.ID, m)
			return nil
		} else {
			slog.Debug("an owed quota limit hit still cannot be recorded", "bot", bot.ID, "error", err)
			if throttle {
				s.backOff(bot.ID, m)
			}
		}
	}
	if !sameIdentity(m.identity, identity) {
		return nil
	}
	if !quota.LimitHitBlocksModel(&hit, s.RunningModel(ctx, bot)) {
		return nil
	}
	return &hit
}
