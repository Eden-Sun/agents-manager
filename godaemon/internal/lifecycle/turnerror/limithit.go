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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type QuotaAccess interface {
	ResolveKey(ctx context.Context, host, provider string, identity *string) (ports.QuotaKey, error)
	Snapshot(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error)
	StoreSnapshot(ctx context.Context, key ports.QuotaKey, snapshot ports.QuotaSnapshot) error
}

type LimitHost interface {
	NoFiveHour(key ports.QuotaKey) bool
	StampQueued(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error
	NextResetForBot(ctx context.Context, bot db.Bot) *string
	HostUTCOffsetSecs(host ports.HostID) (int32, bool)
	ClaudeLimitRecorded(ctx context.Context, bot db.Bot, hit quota.LimitHit)
}

type MarkerDeps struct {
	DB     *db.CoreStore
	Clock  ports.Clock
	Quotas QuotaAccess
	Host   LimitHost

	OnPhone func(bot string) bool
}

type Marker struct {
	d    MarkerDeps
	owed owedMarks
}

func NewMarker(d MarkerDeps) *Marker {
	return &Marker{d: d, owed: owedMarks{marks: map[ports.BotID]mark{}}}
}

type agyPool int

const (
	agyGemini agyPool = iota
	agyClaudeGPT
)

func (p agyPool) bucket() string {
	return p.buckets(false)
}

func (p agyPool) buckets(weekly bool) string {
	if p == agyClaudeGPT {
		if weekly {
			return quota.AgyClaudeGPTWeeklyBucket
		}
		return quota.AgyClaudeGPTBucket
	}
	if weekly {
		return quota.AgyGeminiWeeklyBucket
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
	pool   agyPool
	until  *string
	bucket *string
	hours  int64
}

type mark struct {
	banner   banner
	identity *string
	line     string
	at       string
	nextTry  time.Time
}

func some(s string, ok bool) *string {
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
	out := quota.LimitHit{Message: m.line, At: m.at}
	switch m.banner.kind {
	case bannerClaude:
		out.Until = some(classify.FallbackUntil(m.line, m.at))
		out.Bucket = some(classify.BannerBucket(m.line))
	case bannerAgy:
		out.Until = some(classify.AgyResetUntil(m.line, m.at))
		if out.Until == nil {
			out.Until = some(classify.FallbackUntil("individual quota reached", m.at))
		}
		out.Bucket = some(m.banner.pool.bucket(), true)
	case bannerCodex:
		out.Until = m.banner.until
	case bannerGrok:
		if at, ok := quota.ParseUTC(m.at); ok {
			out.Until = some(iso(at.Add(time.Duration(m.banner.hours)*time.Hour)), true)
		}
		out.Bucket = m.banner.bucket
	}
	return out
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func (s *Marker) expired(hit *quota.LimitHit) bool {
	return quota.LimitHitExpired(hit, s.d.Clock.Now())
}

func (s *Marker) billingIdentity(ctx context.Context, bot db.Bot) (*string, error) {
	var identity *string
	err := s.d.DB.Read(func(q db.CoreConn) (err error) {
		identity, err = runquota.BillingIdentity(ctx, q, bot)
		return err
	})
	return identity, err
}

func (s *Marker) botHost(ctx context.Context, bot ports.BotID) (string, error) {
	var host string
	err := s.d.DB.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (s *Marker) MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if bot.Kind != "claude" || (s.d.OnPhone != nil && s.d.OnPhone(bot.ID)) {
		return nil
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return nil
	}
	identity, err := s.billingIdentity(ctx, bot)
	if err != nil {
		return err
	}
	if s.claudeFiveHourExempt(ctx, bot.ID, identity, line) {
		slog.Info("5-hour limit banner on an identity without a 5-hour window; not recorded", "bot", bot.ID, "line", line)
		return nil
	}
	fresh := s.claudeHitIsFresh(ctx, bot.ID, identity, line)
	hit, err := s.markLimitHit(ctx, bot, line, banner{kind: bannerClaude})
	if err != nil {
		return err
	}
	if fresh {
		s.d.Host.ClaudeLimitRecorded(ctx, bot, hit)
	}
	return nil
}

func (s *Marker) claudeKey(ctx context.Context, bot ports.BotID, identity *string) (ports.QuotaKey, bool) {
	host, err := s.botHost(ctx, bot)
	if err != nil {
		return "", false
	}
	key, err := s.d.Quotas.ResolveKey(ctx, host, "claude", identity)
	return key, err == nil
}

func (s *Marker) claudeFiveHourExempt(ctx context.Context, bot ports.BotID, identity *string, line string) bool {
	if bucket, ok := classify.BannerBucket(line); !ok || bucket != "five_hour" {
		return false
	}
	key, ok := s.claudeKey(ctx, bot, identity)
	return ok && s.d.Host.NoFiveHour(key)
}

func (s *Marker) claudeHitIsFresh(ctx context.Context, bot ports.BotID, identity *string, line string) bool {
	key, ok := s.claudeKey(ctx, bot, identity)
	if !ok {
		return false
	}
	snapshot, err := s.d.Quotas.Snapshot(ctx, key)
	if err != nil {
		return false
	}
	if snapshot == nil || snapshot.LimitHit == nil {
		return true
	}
	previous := fromPort(snapshot.LimitHit)
	return previous.Message != line || s.expired(&previous)
}

func (s *Marker) MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error {
	if bot.Kind != "agy" {
		return nil
	}
	_, err := s.markLimitHit(ctx, bot, line, banner{kind: bannerAgy, pool: s.agyPool(ctx, bot, line)})
	return err
}

func (s *Marker) agyPool(ctx context.Context, bot db.Bot, line string) agyPool {
	var run *db.Run
	if err := s.d.DB.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot.ID)
		return err
	}); err != nil {
		run = nil
	}
	model := bot.Model
	if run != nil && run.RuntimeModel != nil {
		model = run.RuntimeModel
	}
	var claudeGPT bool
	if model != nil {
		claudeGPT = quota.IsClaudeGPTModel(*model)
	} else {
		lower := strings.ToLower(line)
		claudeGPT = strings.Contains(lower, "claude") || strings.Contains(lower, "gpt")
	}
	if claudeGPT {
		return agyClaudeGPT
	}
	return agyGemini
}

func (s *Marker) MarkCodexLimitHit(ctx context.Context, bot db.Bot, notice string) error {
	switch bot.Kind {
	case "codex":
		_, err := s.markLimitHit(ctx, bot, notice, banner{kind: bannerCodex, until: s.codexBannerUntil(ctx, bot, notice)})
		return err
	case "grok":
		bucket, hours := screen.GrokLimitWindow(notice)
		_, err := s.markLimitHit(ctx, bot, notice, banner{kind: bannerGrok, bucket: some(bucket, bucket != ""), hours: hours})
		return err
	}
	return nil
}

func (s *Marker) codexBannerUntil(ctx context.Context, bot db.Bot, notice string) *string {
	if !strings.Contains(strings.ToLower(notice), "try again at") {
		return nil
	}
	host, err := s.botHost(ctx, bot.ID)
	if err == nil && host == hosts.LocalHost {
		return some(screen.ParseCodexTryAgain(notice))
	}
	if err == nil {
		if offset, ok := s.d.Host.HostUTCOffsetSecs(host); ok {
			if until, ok := screen.ParseCodexTryAgainOffset(notice, offset); ok {
				return &until
			}
		}
	}
	if until := s.d.Host.NextResetForBot(ctx, bot); until != nil {
		return until
	}
	return some(iso(s.d.Clock.Now().Add(5*time.Hour)), true)
}

func (s *Marker) markLimitHit(ctx context.Context, bot db.Bot, line string, b banner) (quota.LimitHit, error) {
	identity, err := s.billingIdentity(ctx, bot)
	if err != nil {
		return quota.LimitHit{}, err
	}
	m := mark{banner: b, identity: identity, line: line, at: db.Now()}
	if old, ok := s.owed.get(bot.ID); ok && sameIdentity(old.identity, identity) && old.line == line {
		m.banner, m.at = old.banner, old.at
	}
	hit, err := s.record(ctx, bot.ID, m)
	if err != nil {
		slog.Warn("a quota limit hit could not be recorded; it is owed and holds this bot", "bot", bot.ID, "error", err, "line", line)
		s.owed.owe(bot.ID, m)
		return quota.LimitHit{}, err
	}
	s.owed.settled(bot.ID, m)
	return hit, nil
}

func (s *Marker) record(ctx context.Context, bot ports.BotID, m mark) (quota.LimitHit, error) {
	host, err := s.botHost(ctx, bot)
	if err != nil {
		return quota.LimitHit{}, err
	}
	var hit quota.LimitHit
	switch m.banner.kind {
	case bannerClaude:
		hit, err = s.recordClaude(ctx, host, m)
	case bannerAgy:
		hit, err = s.recordAgy(ctx, host, m)
	case bannerCodex:
		hit, err = s.recordCodex(ctx, host, m)
	case bannerGrok:
		hit, err = s.recordGrok(ctx, host, m)
	}
	if err != nil {
		return quota.LimitHit{}, err
	}
	if err := s.d.Host.StampQueued(ctx, bot, m.identity, hit); err != nil {
		return quota.LimitHit{}, err
	}
	return hit, nil
}

func (s *Marker) load(ctx context.Context, host, provider string, identity *string) (ports.QuotaKey, *ports.QuotaSnapshot, error) {
	key, err := s.d.Quotas.ResolveKey(ctx, host, provider, identity)
	if err != nil {
		return "", nil, err
	}
	snapshot, err := s.d.Quotas.Snapshot(ctx, key)
	return key, snapshot, err
}

func (s *Marker) store(ctx context.Context, key ports.QuotaKey, q ports.QuotaSnapshot, hit quota.LimitHit) error {
	q.LimitHit = &ports.LimitHit{Message: hit.Message, Until: hit.Until, At: hit.At, Bucket: hit.Bucket}
	q.UpdatedAt = db.Now()
	return s.d.Quotas.StoreSnapshot(ctx, key, q)
}

func newSnapshot(host, source string, account *string) *ports.QuotaSnapshot {
	return &ports.QuotaSnapshot{UpdatedAt: db.Now(), Source: source, Account: account, Host: host}
}

func fromPort(h *ports.LimitHit) quota.LimitHit {
	return quota.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
}

func (s *Marker) standing(q *ports.QuotaSnapshot) *quota.LimitHit {
	if q == nil || q.LimitHit == nil {
		return nil
	}
	old := fromPort(q.LimitHit)
	if s.expired(&old) {
		return nil
	}
	return &old
}

func (s *Marker) recordClaude(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, q, err := s.load(ctx, host, "claude", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	if q == nil {
		q = newSnapshot(host, "claude-limit-hit", m.identity)
	}
	hit := m.hit()
	if until, ok := classify.SaturateBucket(q, m.line, m.at); ok {
		hit.Until = &until
	}
	return hit, s.store(ctx, key, *q, hit)
}

func agyWindowCritical(w *ports.Window) bool {
	return w != nil && 100-w.UsedPct < quota.CriticalRemainingPct
}

func agyHitIsWeekly(m mark, five, week *ports.Window) bool {
	lower := strings.ToLower(m.line)
	if strings.Contains(lower, "5-hour usage limit reached") {
		return false
	}
	if strings.Contains(lower, "weekly") {
		return true
	}
	if screen, ok := classify.AgyResetUntil(m.line, m.at); ok {
		until, okU := quota.ParseUTC(screen)
		at, okAt := quota.ParseUTC(m.at)
		if okU && okAt {
			if until.Sub(at) > quota.FiveHourLen {
				return true
			}
			if week != nil && week.ResetsAt != nil {
				if resets, okR := quota.ParseUTC(*week.ResetsAt); okR {
					diff := until.Sub(resets)
					if diff < 0 {
						diff = -diff
					}
					if diff <= quota.SameWindowSlack {
						return true
					}
				}
			}
		}
	}
	return agyWindowCritical(week) && !agyWindowCritical(five)
}

func agySamePoolBucket(bucket *string, pool agyPool) bool {
	if bucket == nil {
		return false
	}
	switch *bucket {
	case quota.AgyGeminiBucket, quota.AgyGeminiWeeklyBucket:
		return pool == agyGemini
	case quota.AgyClaudeGPTBucket, quota.AgyClaudeGPTWeeklyBucket:
		return pool == agyClaudeGPT
	}
	return false
}

func agyHitKey(message string) string {
	lower := strings.ToLower(message)
	if at := strings.Index(lower, "resets in"); at >= 0 {
		lower = strings.TrimRightFunc(lower[:at], func(r rune) bool { return r == ' ' || r == '.' })
	}
	return lower
}

func (s *Marker) recordAgy(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, q, err := s.load(ctx, host, "agy", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	hit.Message = classify.AgyHitMessage(m.line)
	if q == nil {
		q = newSnapshot(host, "agy-limit-hit", m.identity)
	}
	five, week := &q.FiveHour, &q.SevenDay
	if m.banner.pool == agyClaudeGPT {
		five, week = &q.ClaudeGPTFiveHour, &q.ClaudeGPTWeekly
	}
	weekly := agyHitIsWeekly(m, *five, *week)
	if old := s.standing(q); old != nil && agySamePoolBucket(old.Bucket, m.banner.pool) && agyHitKey(old.Message) == agyHitKey(hit.Message) {
		if laterUntil(old.Until, hit.Until) {
			hit.Until = old.Until
		}
		if oldAt, okOld := quota.ParseUTC(old.At); okOld {
			if at, okAt := quota.ParseUTC(hit.At); okAt && oldAt.After(at) {
				hit.At = old.At
			}
		}
		if old.Bucket != nil && (*old.Bucket == quota.AgyGeminiWeeklyBucket || *old.Bucket == quota.AgyClaudeGPTWeeklyBucket) {
			weekly = true
		}
	}
	hit.Bucket = some(m.banner.pool.buckets(weekly), true)
	window := five
	if weekly {
		window = week
	}
	if _, hasScreen := classify.AgyResetUntil(m.line, m.at); !hasScreen {
		if w := *window; w != nil && w.ResetsAt != nil {
			reset, ok := quota.ParseUTC(*w.ResetsAt)
			at, okAt := quota.ParseUTC(m.at)
			if ok && okAt && reset.After(at) {
				hit.Until = w.ResetsAt
			}
		}
	}
	if w := *window; w != nil {
		at := m.at
		w.UsedPct, w.ObservedAt = 100, &at
		if w.ResetsAt == nil {
			w.ResetsAt = hit.Until
		}
	} else {
		*window = &ports.Window{UsedPct: 100, ResetsAt: hit.Until}
	}
	return hit, s.store(ctx, key, *q, hit)
}

func (s *Marker) recordCodex(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, q, err := s.load(ctx, host, "codex", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	if old := s.standing(q); old != nil && old.Message == hit.Message {
		return *old, nil
	}
	if q == nil {
		q = newSnapshot(host, "codex-limit-hit", nil)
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
	return hit, s.store(ctx, key, *q, hit)
}

func laterUntil(a, b *string) bool {
	switch {
	case a != nil && b != nil:
		at, okA := quota.ParseUTC(*a)
		bt, okB := quota.ParseUTC(*b)
		return okA && (!okB || at.After(bt))
	case a == nil && b != nil:
		return true
	}
	return false
}

func (s *Marker) recordGrok(ctx context.Context, host string, m mark) (quota.LimitHit, error) {
	key, q, err := s.load(ctx, host, "grok", m.identity)
	if err != nil {
		return quota.LimitHit{}, err
	}
	hit := m.hit()
	if old := s.standing(q); old != nil && (old.Message == hit.Message || !laterUntil(hit.Until, old.Until)) {
		return *old, nil
	}
	if q == nil {
		q = newSnapshot(host, "grok-limit-hit", m.identity)
	}
	fill := func(w **ports.Window) {
		if *w == nil {
			*w = &ports.Window{}
		}
		(*w).UsedPct = 100
	}
	if hit.Bucket != nil {
		switch *hit.Bucket {
		case "seven_day":
			fill(&q.SevenDay)
		case "five_hour":
			fill(&q.FiveHour)
		}
	}
	return hit, s.store(ctx, key, *q, hit)
}
