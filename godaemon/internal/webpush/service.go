package webpush

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	MainThrottle       = 30 * time.Second
	BlockedSettle      = 3 * time.Second
	PresenceStale      = 90 * time.Second
	PresenceActiveSec  = uint64(60)
	DesktopActiveSec   = uint64(180)
	BodyMax            = 80
	ShortMaxChars      = 40
	LongBody           = "長訊息，點開查看完整內容"
	DefaultReadDelay   = 20 * time.Second
	DefaultLineWait    = 20 * time.Second
	AuthThrottle       = time.Hour
	QuotaThrottle      = time.Hour
	IncidentThrottle   = 30 * time.Second
	maxPresenceClients = 64
)

type MainKind int

const (
	MainDone MainKind = iota
	MainBlocked
)

type ReadTargetKind int

const (
	ReadTargetMessage ReadTargetKind = iota
	ReadTargetSince
)

type ReadTarget struct {
	Kind      ReadTargetKind
	MessageID *string
	Since     ports.MonoTime
}

type Presence struct {
	BotID    *string
	Visible  bool
	IdleSecs uint64
	Mobile   bool
	Received ports.MonoTime
}

type sentKey struct {
	botID string
	kind  MainKind
}

type sentPush struct {
	seq  uint64
	tag  string
	read ReadTarget
}

type BroadcastResult struct {
	Sent    int
	Removed int
	Failed  int
	Reasons []string
}

type ReadMarksChecker interface {
	Covers(ctx context.Context, botID, messageID string) (bool, error)
}

type PushWorthSample struct {
	BotID      string
	ProjectID  string
	Kind       string
	TurnID     string
	UserPrompt string
	Reply      string
}

type PushWorthEvaluator interface {
	Evaluate(ctx context.Context, sample PushWorthSample) (*float64, error)
	ShouldNotifyProb(prob float64) bool
}

type MessageTranslator interface {
	AutoTranslateEnabled(ctx context.Context) bool
	NeedsTranslate(text string) bool
	Translate(ctx context.Context, id, text string) (string, error)
}

type BlockedTextProvider interface {
	PendingQuestionText(ctx context.Context, botID string) string
	BlockedReasonText(ctx context.Context, runID string) string
}

type ResetSnoozeReader interface {
	SnoozedKeys(ctx context.Context, now time.Time) map[string]bool
}

type Deps struct {
	DataDir     string
	FS          ports.LocalFS
	HTTP        ports.PushHTTPClient
	Clock       ports.Clock
	Tasks       ports.BgTasks
	Store       *db.CoreStore
	PushSubject func(ctx context.Context) string
	ReadMarks   ReadMarksChecker
	PushWorth   PushWorthEvaluator
	Translator  MessageTranslator
	BlockedText BlockedTextProvider
	ResetSnooze ResetSnoozeReader
	ReadDelay   *time.Duration
	LineWait    *time.Duration
}

type Service struct {
	d Deps

	fileMu     sync.Mutex
	lastReadMu sync.Mutex
	lastRead   map[string]ports.MonoTime
	sentMu     sync.Mutex
	sent       map[sentKey]sentPush
	sentSeq    atomic.Uint64
	presenceMu sync.Mutex
	presence   map[string]Presence

	schedWaitMu       sync.Mutex
	schedWaitNotified map[string]bool
	authQuota         *AuthQuotaNotifier
}

func New(d Deps) (*Service, error) {
	if d.DataDir == "" || d.FS == nil || d.HTTP == nil || d.Clock == nil {
		return nil, errors.New("webpush.New: DataDir, FS, HTTP, and Clock are required")
	}
	return &Service{
		d:                 d,
		lastRead:          make(map[string]ports.MonoTime),
		sent:              make(map[sentKey]sentPush),
		presence:          make(map[string]Presence),
		schedWaitNotified: make(map[string]bool),
		authQuota:         NewAuthQuotaNotifier(d.Clock),
	}, nil
}

func (s *Service) AuthQuota() *AuthQuotaNotifier { return s.authQuota }

func (s *Service) readDelay() time.Duration {
	if s.d.ReadDelay != nil {
		return *s.d.ReadDelay
	}
	return DefaultReadDelay
}

func (s *Service) lineWait() time.Duration {
	if s.d.LineWait != nil {
		return *s.d.LineWait
	}
	return DefaultLineWait
}

func (s *Service) configuredSubject(ctx context.Context) string {
	if s.d.PushSubject == nil {
		return ""
	}
	return s.d.PushSubject(ctx)
}

func (s *Service) SettingEnabled(ctx context.Context, key string) bool {
	return SettingEnabled(ctx, s.d.FS, s.d.DataDir, key)
}

func (s *Service) RecordPresence(clientID string, p Presence) {
	now := s.d.Clock.MonoNow()
	if p.Received == 0 {
		p.Received = now
	}
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	for k, v := range s.presence {
		if s.d.Clock.Since(v.Received) >= PresenceStale*4 {
			delete(s.presence, k)
		}
	}
	if _, exists := s.presence[clientID]; exists || len(s.presence) < maxPresenceClients {
		s.presence[clientID] = p
	}
}

func (s *Service) ClearPresence() {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	clear(s.presence)
}

func (s *Service) UserIsWatching(botID string) bool {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	for _, p := range s.presence {
		if !p.Visible || p.BotID == nil || *p.BotID != botID {
			continue
		}
		elapsed := s.d.Clock.Since(p.Received)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < PresenceStale && p.IdleSecs+uint64(elapsed/time.Second) <= PresenceActiveSec {
			return true
		}
	}
	return false
}

func (s *Service) UserIsPresent() bool {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	for _, p := range s.presence {
		if !p.Visible {
			continue
		}
		elapsed := s.d.Clock.Since(p.Received)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < PresenceStale && p.IdleSecs+uint64(elapsed/time.Second) <= PresenceActiveSec {
			return true
		}
	}
	return false
}

func (s *Service) PhoneInForeground() bool {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	for _, p := range s.presence {
		if !p.Mobile || !p.Visible {
			continue
		}
		elapsed := s.d.Clock.Since(p.Received)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < PresenceStale {
			return true
		}
	}
	return false
}

func (s *Service) DesktopInUse() bool {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	for _, p := range s.presence {
		if p.Mobile || !p.Visible {
			continue
		}
		elapsed := s.d.Clock.Since(p.Received)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < PresenceStale && p.IdleSecs+uint64(elapsed/time.Second) <= DesktopActiveSec {
			return true
		}
	}
	return false
}

func (s *Service) DesktopSuppresses(ctx context.Context) bool {
	return s.SettingEnabled(ctx, "suppress_when_desktop_active") && s.DesktopInUse()
}

func (s *Service) Broadcast(ctx context.Context, subject string, payload map[string]any) (int, int, int) {
	isClose, _ := payload["close"].(bool)
	if !isClose && s.PhoneInForeground() {
		return 0, 0, 0
	}
	r := s.BroadcastDetail(ctx, subject, payload)
	return r.Sent, r.Removed, r.Failed
}

func (s *Service) loadSubsLocked(ctx context.Context) []Subscription {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return loadSubs(ctx, s.d.FS, s.d.DataDir)
}

func (s *Service) loadOrCreateKeyLocked(ctx context.Context) (*ecdsa.PrivateKey, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return loadOrCreateKey(ctx, s.d.FS, s.d.DataDir)
}

func (s *Service) pruneGoneSubsLocked(ctx context.Context, gone []string) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	cur, err := readSubs(ctx, s.d.FS, s.d.DataDir)
	if err != nil {
		slog.Warn("web push: could not read subscriptions to prune", "error", err)
		return
	}
	cur = slices.DeleteFunc(cur, func(sub Subscription) bool {
		return slices.Contains(gone, sub.Endpoint)
	})
	if err := saveSubs(ctx, s.d.FS, s.d.DataDir, cur); err != nil {
		slog.Warn("web push: could not prune subscriptions", "error", err)
	}
}

func (s *Service) BroadcastDetail(ctx context.Context, subject string, payload map[string]any) BroadcastResult {
	subs := s.loadSubsLocked(ctx)

	if isClose, _ := payload["close"].(bool); isClose {
		subs = slices.DeleteFunc(subs, func(sub Subscription) bool {
			return IsAppleEndpoint(sub.Endpoint)
		})
	}
	if len(subs) == 0 {
		return BroadcastResult{Reasons: []string{}}
	}

	sk, err := s.loadOrCreateKeyLocked(ctx)
	if err != nil {
		slog.Warn("web push: vapid key unavailable", "error", err)
		return BroadcastResult{Failed: len(subs), Reasons: []string{"vapid key unavailable"}}
	}

	body, err := serdejson.Marshal(payload)
	if err != nil {
		return BroadcastResult{Failed: len(subs), Reasons: []string{err.Error()}}
	}
	nowSecs := uint64(max(s.d.Clock.Now().Unix(), 0))

	outcomes := make([]SendOutcome, len(subs))
	var wg sync.WaitGroup
	for i, sub := range subs {
		wg.Add(1)
		go func(idx int, sub Subscription) {
			defer gosafe.Recover("webpush.Service.BroadcastDetail")
			defer wg.Done()
			outcomes[idx] = sendViaHTTP(ctx, s.d.HTTP, sk, subject, sub, body, nowSecs)
		}(i, sub)
	}
	wg.Wait()

	var sent, failed int
	var gone []string
	reasons := []string{}
	for i, out := range outcomes {
		switch out.Kind {
		case OutcomeSent:
			sent++
		case OutcomeGone:
			gone = append(gone, subs[i].Endpoint)
		case OutcomeFailed:
			failed++
			slog.Warn("web push send failed", "reason", out.Reason)
			if !slices.Contains(reasons, out.Reason) {
				reasons = append(reasons, out.Reason)
			}
		}
	}

	if len(gone) > 0 {
		s.pruneGoneSubsLocked(ctx, gone)
	}

	return BroadcastResult{
		Sent:    sent,
		Removed: len(gone),
		Failed:  failed,
		Reasons: reasons,
	}
}

func (s *Service) SendPlain(ctx context.Context, payload map[string]any) {
	if !s.hasSubs(ctx) {
		return
	}
	subject := s.configuredSubject(ctx)
	bctx, cancel := context.WithTimeout(ctx, BroadcastTimeout)
	defer cancel()
	s.Broadcast(bctx, subject, payload)
}

func (s *Service) lastReadAt(botID string) (ports.MonoTime, bool) {
	s.lastReadMu.Lock()
	defer s.lastReadMu.Unlock()
	at, ok := s.lastRead[botID]
	return at, ok
}

func (s *Service) recordBotRead(botID string) {
	s.lastReadMu.Lock()
	defer s.lastReadMu.Unlock()
	s.lastRead[botID] = s.d.Clock.MonoNow()
}

func (s *Service) recordSent(botID string, kind MainKind, seq uint64, tag string, read ReadTarget) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	s.sent[sentKey{botID: botID, kind: kind}] = sentPush{seq: seq, tag: tag, read: read}
}

func (s *Service) takeSentTag(botID string, kind MainKind, seq uint64) (string, bool) {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	key := sentKey{botID: botID, kind: kind}
	entry, ok := s.sent[key]
	if !ok || entry.seq != seq {
		return "", false
	}
	delete(s.sent, key)
	return entry.tag, true
}

type pendingSentItem struct {
	kind MainKind
	seq  uint64
	read ReadTarget
}

func (s *Service) snapshotSentForBot(botID string) []pendingSentItem {
	s.sentMu.Lock()
	defer s.sentMu.Unlock()
	var pending []pendingSentItem
	for k, v := range s.sent {
		if k.botID == botID {
			pending = append(pending, pendingSentItem{kind: k.kind, seq: v.seq, read: v.read})
		}
	}
	return pending
}

func (s *Service) IsRead(ctx context.Context, botID string, read ReadTarget) bool {
	switch read.Kind {
	case ReadTargetMessage:
		if read.MessageID == nil || s.d.ReadMarks == nil {
			return false
		}
		ok, err := s.d.ReadMarks.Covers(ctx, botID, *read.MessageID)
		return err == nil && ok
	case ReadTargetSince:
		at, ok := s.lastReadAt(botID)
		return ok && at >= read.Since
	default:
		return false
	}
}

func (s *Service) closeSent(ctx context.Context, botID string, kind MainKind, seq uint64) {
	tag, ok := s.takeSentTag(botID, kind, seq)
	if !ok {
		return
	}

	subject := s.configuredSubject(ctx)
	bctx, cancel := context.WithTimeout(ctx, BroadcastTimeout)
	defer cancel()
	s.Broadcast(bctx, subject, map[string]any{"tag": tag, "close": true})
}

func (s *Service) OnBotRead(ctx context.Context, botID string) {
	s.recordBotRead(botID)

	pending := s.snapshotSentForBot(botID)
	if len(pending) == 0 {
		return
	}
	run := func(runCtx context.Context) {
		for _, it := range pending {
			if s.IsRead(runCtx, botID, it.read) {
				s.closeSent(runCtx, botID, it.kind, it.seq)
			}
		}
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-close-read", run)
		return
	}
	run(context.WithoutCancel(ctx))
}

func (s *Service) hasSubs(ctx context.Context) bool {
	return len(s.loadSubsLocked(ctx)) > 0
}
