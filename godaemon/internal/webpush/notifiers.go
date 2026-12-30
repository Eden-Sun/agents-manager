package webpush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type WsEvent struct {
	Seq  uint64
	Kind string
	Data map[string]any
}

type MainNotifier struct {
	clock ports.Clock

	mu          sync.Mutex
	lastKey     map[sentKey]string
	lastSent    map[sentKey]ports.MonoTime
	blockedOpen map[string]bool
	updatesSeen map[string]bool
	settle      *time.Duration
	episode     atomic.Uint64
}

func NewMainNotifier(clock ports.Clock) *MainNotifier {
	return &MainNotifier{
		clock:       clock,
		lastKey:     make(map[sentKey]string),
		lastSent:    make(map[sentKey]ports.MonoTime),
		blockedOpen: make(map[string]bool),
		updatesSeen: make(map[string]bool),
	}
}

func (n *MainNotifier) SetSettle(d time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settle = &d
}

func (n *MainNotifier) settleDuration() time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.settle != nil {
		return *n.settle
	}
	return BlockedSettle
}

func (n *MainNotifier) Admit(botID string, kind MainKind, key string, watching bool) bool {
	id := sentKey{botID: botID, kind: kind}
	now := n.clock.MonoNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.lastKey[id] == key {
		return false
	}
	n.lastKey[id] = key
	if watching {
		return false
	}
	if prev, ok := n.lastSent[id]; ok && n.clock.Since(prev) < MainThrottle {
		return false
	}
	n.lastSent[id] = now
	return true
}

func (n *MainNotifier) ReleaseThrottle(botID string, kind MainKind) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.lastSent, sentKey{botID: botID, kind: kind})
}

func (n *MainNotifier) markBlockedOpen(botID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.blockedOpen[botID] {
		return false
	}
	n.blockedOpen[botID] = true
	return true
}

func (n *MainNotifier) clearBlockedOpen(botID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.blockedOpen, botID)
}

func (n *MainNotifier) markUpdateSeen(key string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.updatesSeen[key] {
		return false
	}
	n.updatesSeen[key] = true
	return true
}

func (s *Service) pushLine(ctx context.Context, id, raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	work := text
	if s.d.Translator != nil && s.d.Translator.AutoTranslateEnabled(ctx) && s.d.Translator.NeedsTranslate(text) {
		tctx, cancel := context.WithTimeout(ctx, s.lineWait())
		translated, err := s.d.Translator.Translate(tctx, id, raw)
		cancel()
		if err == nil {
			if tr := strings.TrimSpace(translated); tr != "" {
				work = tr
			}
		}
	}
	nonblank := 0
	for _, line := range strings.Split(work, "\n") {
		if strings.TrimSpace(line) != "" {
			nonblank++
		}
	}
	if nonblank <= 1 && utf8.RuneCountInString(work) <= ShortMaxChars {
		return FirstLine(work, BodyMax)
	}
	return LongBody
}

func (s *Service) projectLabel(ctx context.Context, projectID string) string {
	if s.d.Store == nil {
		return ""
	}
	var label string
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT label FROM projects WHERE id = ? LIMIT 1", projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&label)...)
		}
		return rows.Err()
	})
	return label
}

func (s *Service) sendMain(ctx context.Context, n *MainNotifier, bot db.Bot, kind MainKind, key string, read ReadTarget, jevCheck *PushWorthSample, lineFn func(context.Context) string) {
	desktop := s.DesktopSuppresses(ctx)
	if !n.Admit(bot.ID, kind, key, s.UserIsWatching(bot.ID) || s.PhoneInForeground() || desktop) {
		return
	}
	if delay := s.readDelay(); delay > 0 {
		if err := s.d.Clock.Sleep(ctx, delay); err != nil {
			return
		}
	}
	if s.IsRead(ctx, bot.ID, read) || s.PhoneInForeground() {
		return
	}
	if s.DesktopSuppresses(ctx) {
		n.ReleaseThrottle(bot.ID, kind)
		return
	}
	if jevCheck != nil && s.d.PushWorth != nil {
		prob, err := s.d.PushWorth.Evaluate(ctx, *jevCheck)
		switch {
		case err != nil:
			slog.Debug("web push: Jev filter failed, falling back to notify", "bot", bot.Name, "turn", key, "error", err)
		case prob != nil && !s.d.PushWorth.ShouldNotifyProb(*prob):
			slog.Info("web push: suppressed by Jev (low-priority reply)", "bot", bot.Name, "turn", key, "prob", *prob)
			n.ReleaseThrottle(bot.ID, kind)
			return
		}
	}
	project := s.projectLabel(ctx, bot.ProjectID)
	payload := MainPayload(bot.ID, bot.Name, project, kind, lineFn(ctx))
	if s.IsRead(ctx, bot.ID, read) || s.PhoneInForeground() {
		return
	}
	if s.DesktopSuppresses(ctx) {
		n.ReleaseThrottle(bot.ID, kind)
		return
	}
	seq := s.sentSeq.Add(1)
	tag, _ := payload["tag"].(string)
	s.recordSent(bot.ID, kind, seq, tag, read)

	subject := s.configuredSubject(ctx)
	bctx, cancel := context.WithTimeout(ctx, BroadcastTimeout)
	s.Broadcast(bctx, subject, payload)
	cancel()

	if s.IsRead(ctx, bot.ID, read) {
		s.closeSent(ctx, bot.ID, kind, seq)
	}
}

func (s *Service) newestInTurn(ctx context.Context, turnID string) *string {
	if s.d.Store == nil {
		return nil
	}
	var id string
	found := false
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM messages WHERE turn_id = ? ORDER BY rowid DESC LIMIT 1", turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(db.StrictDests(&id)...)
		}
		return rows.Err()
	})
	if !found {
		return nil
	}
	return &id
}

func (s *Service) userTriggered(ctx context.Context, turnID string) bool {
	if s.d.Store == nil {
		return false
	}
	var ok bool
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT EXISTS(SELECT 1 FROM turns t WHERE t.id = ? AND t.queue_class = 'user' AND EXISTS(SELECT 1 FROM messages m WHERE m.turn_id = t.id AND "+db.UserSideSQL("m.")+" AND m.relay_from IS NULL))", turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&ok)...)
		}
		return rows.Err()
	})
	return ok
}

func (s *Service) builtinCommandTurn(ctx context.Context, turnID string) bool {
	if s.d.Store == nil {
		return false
	}
	var isBuiltin bool
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT "+db.UserTextSQL("")+" FROM messages WHERE turn_id = ? AND "+db.UserSideSQL("")+" AND relay_from IS NULL", turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var content string
			if err := rows.Scan(db.StrictDests(&content)...); err != nil {
				return err
			}
			if IsBuiltinSlash(content) {
				isBuiltin = true
				return nil
			}
		}
		return rows.Err()
	})
	if isBuiltin {
		return true
	}
	var isCompact bool
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		query := "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'system' AND " + db.AnyCompactNoteSQL("content") + ")"
		rows, err := q.QueryContext(ctx, query, turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&isCompact)...)
		}
		return rows.Err()
	})
	return isCompact
}

func isOtherTopLevelBot(b db.Bot) bool {
	return b.DeletedAt == nil &&
		b.IsPrimary != 1 &&
		b.ManagedBy != "child" &&
		(b.ParentBotID == nil || strings.TrimSpace(*b.ParentBotID) == "") &&
		(b.Role == nil || *b.Role != "scheduler")
}

func (s *Service) blockedNotifyEnabled(ctx context.Context, b db.Bot) bool {
	if b.IsPrimary == 1 {
		return s.SettingEnabled(ctx, "main_bots")
	}
	return isOtherTopLevelBot(b) && s.SettingEnabled(ctx, "other_bots")
}

func (s *Service) onTurnDone(ctx context.Context, n *MainNotifier, botID, turnID string, failed bool) {
	if !s.SettingEnabled(ctx, "main_bots") || !s.hasSubs(ctx) || s.d.Store == nil {
		return
	}
	var bot *db.Bot
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	if bot == nil || bot.IsPrimary != 1 {
		return
	}
	if s.builtinCommandTurn(ctx, turnID) {
		return
	}
	if failed {
		read := ReadTarget{Kind: ReadTargetMessage, MessageID: s.newestInTurn(ctx, turnID)}
		s.sendMain(ctx, n, *bot, MainDone, turnID, read, nil, func(context.Context) string { return "回合失敗" })
		return
	}
	if !s.userTriggered(ctx, turnID) {
		return
	}
	var mid, replyText string
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT m.id, m.content FROM messages m WHERE m.turn_id = ? AND m.role = 'assistant' "+db.TurnReplyOrderSQL, turnID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(db.StrictDests(&mid, &replyText)...)
		}
		return rows.Err()
	})
	var jevCheck *PushWorthSample
	if strings.TrimSpace(replyText) != "" && s.SettingEnabled(ctx, "jev_filter") {
		var userPrompt string
		_ = s.d.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT "+db.UserTextSQL("")+" FROM messages WHERE turn_id = ? AND "+db.UserSideSQL("")+" AND relay_from IS NULL ORDER BY rowid DESC LIMIT 1", turnID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				return rows.Scan(db.StrictDests(&userPrompt)...)
			}
			return rows.Err()
		})
		jevCheck = &PushWorthSample{
			BotID:      bot.ID,
			ProjectID:  bot.ProjectID,
			Kind:       bot.Kind,
			TurnID:     turnID,
			UserPrompt: userPrompt,
			Reply:      replyText,
		}
	}
	read := ReadTarget{Kind: ReadTargetMessage, MessageID: s.newestInTurn(ctx, turnID)}
	s.sendMain(ctx, n, *bot, MainDone, turnID, read, jevCheck, func(c context.Context) string {
		return s.pushLine(c, mid, replyText)
	})
}

func (s *Service) blockedLine(ctx context.Context, botID, runID string) string {
	text := ""
	if s.d.BlockedText != nil {
		text = s.d.BlockedText.PendingQuestionText(ctx, botID)
		if strings.TrimSpace(text) == "" {
			text = s.d.BlockedText.BlockedReasonText(ctx, runID)
		}
	}
	return s.pushLine(ctx, "push-blocked", text)
}

func (s *Service) onBlocked(ctx context.Context, n *MainNotifier, botID string, episode uint64, opened ports.MonoTime) {
	if settle := n.settleDuration(); settle > 0 {
		if err := s.d.Clock.Sleep(ctx, settle); err != nil {
			return
		}
	}
	if !s.hasSubs(ctx) || s.d.Store == nil {
		return
	}
	var bot *db.Bot
	var run *db.Run
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || bot == nil {
			return err
		}
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	if bot == nil || !s.blockedNotifyEnabled(ctx, *bot) || run == nil || run.AgentStatus != "blocked" {
		return
	}
	s.sendMain(ctx, n, *bot, MainBlocked, fmt.Sprintf("%s:%d", run.ID, episode), ReadTarget{Kind: ReadTargetSince, Since: opened}, nil, func(c context.Context) string {
		return s.blockedLine(c, botID, run.ID)
	})
}

func (s *Service) HandleEvent(ctx context.Context, n *MainNotifier, ev WsEvent) {
	switch ev.Kind {
	case "turn_updated":
		turn, _ := ev.Data["turn"].(map[string]any)
		status, _ := turn["status"].(string)
		if status != "completed" && status != "completed_fallback" && status != "failed" {
			return
		}
		botID, ok1 := ev.Data["bot_id"].(string)
		turnID, ok2 := turn["id"].(string)
		if ok1 && ok2 {
			s.onTurnDone(ctx, n, botID, turnID, status == "failed")
		}
	case "bot_status":
		botID, ok := ev.Data["bot_id"].(string)
		if !ok {
			return
		}
		run, _ := ev.Data["run"].(map[string]any)
		agentStatus, _ := run["agent_status"].(string)
		if agentStatus == "blocked" {
			if n.markBlockedOpen(botID) {
				ep := n.episode.Add(1)
				opened := s.d.Clock.MonoNow()
				fn := func(runCtx context.Context) { s.onBlocked(runCtx, n, botID, ep, opened) }
				if s.d.Tasks != nil {
					s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-blocked", fn)
				} else {
					fn(context.WithoutCancel(ctx))
				}
			}
		} else {
			n.clearBlockedOpen(botID)
		}
	case "upstream_update", "cli_update_done":
		if !s.SettingEnabled(ctx, "updates") {
			return
		}
		key, payload, ok := UpdateNotice(ev.Kind, ev.Data)
		if !ok {
			return
		}
		if n.markUpdateSeen(key) {
			s.SendPlain(ctx, payload)
		}
	}
}

type IncidentNotifier struct {
	clock ports.Clock

	mu         sync.Mutex
	pushedOpen map[string]bool
	lastSent   map[string]ports.MonoTime
}

func NewIncidentNotifier(clock ports.Clock) *IncidentNotifier {
	return &IncidentNotifier{
		clock:      clock,
		pushedOpen: make(map[string]bool),
		lastSent:   make(map[string]ports.MonoTime),
	}
}

func (n *IncidentNotifier) AdmitOpen(incidentID, resource string) bool {
	now := n.clock.MonoNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pushedOpen[incidentID] {
		return false
	}
	if prev, ok := n.lastSent[resource]; ok && n.clock.Since(prev) < IncidentThrottle {
		return false
	}
	n.pushedOpen[incidentID] = true
	n.lastSent[resource] = now
	return true
}

func (n *IncidentNotifier) AdmitResolve(incidentID, resource string) bool {
	now := n.clock.MonoNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.pushedOpen[incidentID] {
		return false
	}
	delete(n.pushedOpen, incidentID)
	n.lastSent[resource] = now
	return true
}

func (s *Service) spawnBroadcast(ctx context.Context, payload map[string]any) {
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) {
			return
		}
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-broadcast", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) liveBotsOnHostCount(ctx context.Context, host string) int {
	if s.d.Store == nil {
		return 0
	}
	var count int
	_ = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ?", host)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&count)
		}
		return rows.Err()
	})
	return count
}

func (s *Service) HandleIncident(ctx context.Context, notifier *IncidentNotifier, inc map[string]any) bool {
	if !s.SettingEnabled(ctx, "hosts") {
		return false
	}
	kind, ok1 := inc["kind"].(string)
	resource, ok2 := inc["resource"].(string)
	status, ok3 := inc["status"].(string)
	if !ok1 || !ok2 || !ok3 {
		return false
	}
	incidentID, _ := inc["id"].(string)
	if incidentID == "" {
		incidentID = resource
	}
	switch kind {
	case "host_disconnected":
		if status == "open" {
			if s.UserIsPresent() || s.PhoneInForeground() {
				return false
			}
			if !notifier.AdmitOpen(incidentID, resource) {
				return false
			}
			affected := s.liveBotsOnHostCount(ctx, resource)
			body := resource + " 已斷線"
			if affected > 0 {
				body = fmt.Sprintf("%s 已斷線（%d 顆 bot 受影響）", resource, affected)
			}
			s.spawnBroadcast(ctx, PlainPayload("主機 "+resource, body, "host:"+resource, "/hosts"))
			return true
		}
		if status == "resolved" {
			if !notifier.AdmitResolve(incidentID, resource) {
				return false
			}
			s.spawnBroadcast(ctx, PlainPayload("主機 "+resource, resource+" 已恢復", "host:"+resource, "/hosts"))
			return true
		}
	case "bot_stopped":
		if s.d.Store != nil {
			var bot *db.Bot
			_ = s.d.Store.Read(func(q db.CoreConn) error {
				var err error
				bot, err = db.Fetch[db.Bot](ctx, q, resource)
				return err
			})
			if bot != nil && (bot.ManagedBy == "child" || bot.ParentBotID != nil) {
				return false
			}
		}
		if s.UserIsWatching(resource) || s.PhoneInForeground() {
			return false
		}
		if s.DesktopSuppresses(ctx) {
			return false
		}
		name := resource
		if detail, ok := inc["detail"].(map[string]any); ok {
			if n, ok := detail["name"].(string); ok && n != "" {
				name = n
			}
		}
		if status == "open" {
			if !notifier.AdmitOpen(incidentID, resource) {
				return false
			}
			s.spawnBroadcast(ctx, PlainPayload(name, name+" 已停止（自動補開失敗）", "bot:"+resource, "/bots/"+resource))
			return true
		}
		if status == "resolved" {
			if !notifier.AdmitResolve(incidentID, resource) {
				return false
			}
			s.spawnBroadcast(ctx, PlainPayload(name, name+" 已恢復", "bot:"+resource, "/bots/"+resource))
			return true
		}
	}
	return false
}

func (s *Service) HandleIncidentEvent(ctx context.Context, notifier *IncidentNotifier, ev WsEvent) {
	if ev.Kind == "supervisor_changed" {
		if inc, ok := ev.Data["incident"].(map[string]any); ok {
			s.HandleIncident(ctx, notifier, inc)
		}
	}
}

type authKey struct {
	host     string
	kind     string
	identity string
}

type quotaKeyPair struct {
	quotaKey string
	bucket   string
	hasBkt   bool
}

type quotaEntry struct {
	until    string
	hasUntil bool
	at       ports.MonoTime
}

type expiryKey struct {
	host    string
	account string
}

type AuthQuotaNotifier struct {
	clock ports.Clock

	mu              sync.Mutex
	authSent        map[authKey]ports.MonoTime
	quotaSent       map[quotaKeyPair]quotaEntry
	loginExpirySent map[expiryKey]string
}

func NewAuthQuotaNotifier(clock ports.Clock) *AuthQuotaNotifier {
	return &AuthQuotaNotifier{
		clock:           clock,
		authSent:        make(map[authKey]ports.MonoTime),
		quotaSent:       make(map[quotaKeyPair]quotaEntry),
		loginExpirySent: make(map[expiryKey]string),
	}
}

func (n *AuthQuotaNotifier) Clear() {
	n.mu.Lock()
	defer n.mu.Unlock()
	clear(n.authSent)
	clear(n.quotaSent)
	clear(n.loginExpirySent)
}

func (n *AuthQuotaNotifier) AdmitAuth(host, kind, identity string) bool {
	key := authKey{host: host, kind: kind, identity: identity}
	now := n.clock.MonoNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	if prev, ok := n.authSent[key]; ok && n.clock.Since(prev) < AuthThrottle {
		return false
	}
	n.authSent[key] = now
	return true
}

func (n *AuthQuotaNotifier) ClearAuth(host, kind, identity string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.authSent, authKey{host: host, kind: kind, identity: identity})
}

func (n *AuthQuotaNotifier) ClearAuthAllKinds(host, identity string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k := range n.authSent {
		if k.host == host && k.identity == identity {
			delete(n.authSent, k)
		}
	}
}

func (n *AuthQuotaNotifier) AdmitQuota(quotaKey string, bucket, until *string) bool {
	key := quotaKeyPair{quotaKey: quotaKey}
	if bucket != nil {
		key.bucket = *bucket
		key.hasBkt = true
	}
	now := n.clock.MonoNow()
	n.mu.Lock()
	defer n.mu.Unlock()
	if prev, ok := n.quotaSent[key]; ok {
		if until != nil {
			if prev.hasUntil && prev.until == *until && n.clock.Since(prev.at) < QuotaThrottle {
				return false
			}
		} else if n.clock.Since(prev.at) < QuotaThrottle {
			return false
		}
	}
	entry := quotaEntry{at: now}
	if until != nil {
		entry.until = *until
		entry.hasUntil = true
	}
	n.quotaSent[key] = entry
	return true
}

func (n *AuthQuotaNotifier) ClearQuota(quotaKey string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for k := range n.quotaSent {
		if k.quotaKey == quotaKey {
			delete(n.quotaSent, k)
		}
	}
}

func (n *AuthQuotaNotifier) AdmitLoginExpiry(host, account, stage string) bool {
	key := expiryKey{host: host, account: account}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.loginExpirySent[key] == stage {
		return false
	}
	n.loginExpirySent[key] = stage
	return true
}

func (n *AuthQuotaNotifier) ClearLoginExpiry(host, account string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.loginExpirySent, expiryKey{host: host, account: account})
}

func (n *AuthQuotaNotifier) ForgetLoginExpiry(host, account, stage string) {
	key := expiryKey{host: host, account: account}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.loginExpirySent[key] == stage {
		delete(n.loginExpirySent, key)
	}
}

func LoginExpiryAdmitted(foreground bool, n *AuthQuotaNotifier, host, account, stage string) bool {
	return !foreground && n.AdmitLoginExpiry(host, account, stage)
}

func modelOfBucket(bucket string) (string, bool) {
	switch bucket {
	case "fable", "opus", "sonnet":
		return bucket, true
	default:
		return "", false
	}
}

type AffectedBot struct {
	ID   string
	Name string
}

func QueryAffectedBots(ctx context.Context, store *db.CoreStore, host, kind string, identity, bucket *string) []AffectedBot {
	if store == nil {
		return nil
	}
	idStr := ""
	if identity != nil {
		idStr = strings.TrimSpace(*identity)
	}
	isDefault := idStr == "" || idStr == "cc0" || idStr == "co0" || idStr == "ag0" || idStr == "agy"
	type row struct {
		id    string
		name  string
		model *string
	}
	var rows []row
	_ = store.Read(func(q db.CoreConn) error {
		var query string
		var args []any
		if isDefault {
			query = `SELECT b.id, b.name, b.model FROM bots b
 JOIN projects p ON p.id = b.project_id
 WHERE b.deleted_at IS NULL
   AND p.host = ?
   AND b.kind = ?
   AND (
     b.identity IS NULL OR TRIM(b.identity) = '' OR b.identity IN ('cc0', 'co0', 'ag0', 'agy') OR b.identity = ?
     OR EXISTS (
       SELECT 1 FROM runs r
       WHERE r.bot_id = b.id
         AND r.state IN ('starting', 'running', 'stopping')
         AND (r.runtime_identity = ? OR (r.runtime_identity IS NULL AND (? IN ('cc0', 'co0', 'ag0', 'agy') OR ? = '')))
     )
   )
 ORDER BY b.is_primary DESC, b.name ASC`
			args = []any{host, kind, idStr, idStr, idStr, idStr}
		} else {
			query = `SELECT b.id, b.name, b.model FROM bots b
 JOIN projects p ON p.id = b.project_id
 WHERE b.deleted_at IS NULL
   AND p.host = ?
   AND b.kind = ?
   AND (
     b.identity = ?
     OR EXISTS (
       SELECT 1 FROM runs r
       WHERE r.bot_id = b.id
         AND r.state IN ('starting', 'running', 'stopping')
         AND r.runtime_identity = ?
     )
   )
 ORDER BY b.is_primary DESC, b.name ASC`
			args = []any{host, kind, idStr, idStr}
		}
		rs, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r row
			if err := rs.Scan(db.StrictDests(&r.id, &r.name, &r.model)...); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if bucket != nil {
		if family, ok := modelOfBucket(*bucket); ok {
			var filtered []AffectedBot
			for _, r := range rows {
				if r.model != nil && strings.Contains(strings.ToLower(*r.model), family) {
					filtered = append(filtered, AffectedBot{ID: r.id, Name: r.name})
				}
			}
			if len(filtered) > 0 {
				return filtered
			}
		}
	}
	out := make([]AffectedBot, len(rows))
	for i, r := range rows {
		out[i] = AffectedBot{ID: r.id, Name: r.name}
	}
	return out
}

func (s *Service) SpawnAuthPush(ctx context.Context, host, kind, identity string) {
	if !s.SettingEnabled(ctx, "auth") {
		return
	}
	if !s.authQuota.AdmitAuth(host, kind, identity) {
		return
	}
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) {
			return
		}
		id := identity
		rows := QueryAffectedBots(runCtx, s.d.Store, host, kind, &id, nil)
		ids := make([]string, len(rows))
		names := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
			names[i] = r.Name
		}
		payload := FormatAuthPayload(host, kind, identity, ids, names)
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-auth", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) SpawnQuotaPush(ctx context.Context, host, base string, bucket, until *string, quotaKey string) {
	if !s.SettingEnabled(ctx, "quota") {
		return
	}
	if !s.authQuota.AdmitQuota(quotaKey, bucket, until) {
		return
	}
	kind := base
	var identity *string
	if k, id, ok := strings.Cut(base, ":"); ok {
		kind = k
		identity = &id
	}
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) {
			return
		}
		rows := QueryAffectedBots(runCtx, s.d.Store, host, kind, identity, bucket)
		ids := make([]string, len(rows))
		names := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
			names[i] = r.Name
		}
		payload := FormatQuotaPayload(host, kind, identity, bucket, until, ids, names, quotaKey, s.d.Clock.Now())
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-quota", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) SpawnLoginExpiryPush(ctx context.Context, host, account, stage string, expiresAtMS int64) {
	if !s.SettingEnabled(ctx, "auth") {
		return
	}
	if !LoginExpiryAdmitted(s.PhoneInForeground(), s.authQuota, host, account, stage) {
		return
	}
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) {
			return
		}
		whereLabel := host
		if host == "local" {
			whereLabel = "本機"
		}
		var title, body string
		if stage == "expired" {
			title = "Claude 登入已過期"
			body = fmt.Sprintf("%s（%s）的 Claude 登入已過期，請重新登入", account, whereLabel)
		} else {
			tz8 := time.FixedZone("UTC+8", 8*3600)
			formatted := time.UnixMilli(expiresAtMS).In(tz8).Format("01/02 15:04 (+8)")
			title = "Claude 登入即將到期"
			body = fmt.Sprintf("%s（%s）的 Claude 登入將於 %s 到期", account, whereLabel, formatted)
		}
		payload := PlainPayload(title, body, fmt.Sprintf("claude_expiry:%s:%s:%s", host, account, stage), "/")
		if s.PhoneInForeground() {
			s.authQuota.ForgetLoginExpiry(host, account, stage)
			return
		}
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-login-expiry", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) SpawnAgyKickstartPush(ctx context.Context, title, body, tag string) {
	if !s.SettingEnabled(ctx, "auth") {
		return
	}
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) || s.PhoneInForeground() {
			return
		}
		payload := PlainPayload(title, body, tag, "/")
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-agy-kickstart", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) ScanResetCredits(ctx context.Context, snap map[string]any, now time.Time) int {
	if !s.SettingEnabled(ctx, "reset_credits") {
		return 0
	}
	seen := loadResetSeen(ctx, s.d.FS, s.d.DataDir)
	ts := now.Unix()
	for k, at := range seen {
		if ts-at >= 7*86400 {
			delete(seen, k)
		}
	}
	var snoozed map[string]bool
	if s.d.ResetSnooze != nil {
		snoozed = s.d.ResetSnooze.SnoozedKeys(ctx, now)
	}
	var fresh []ResetOffer
	for _, o := range ResetOffers(snap, now) {
		if !snoozed[o.Key] && seen[o.ID] == 0 {
			fresh = append(fresh, o)
		}
	}
	if len(fresh) == 0 {
		return 0
	}
	for _, o := range fresh {
		seen[o.ID] = ts
	}
	_ = saveResetSeen(ctx, s.d.FS, s.d.DataDir, seen)
	for _, o := range fresh {
		s.SendPlain(ctx, ResetPayload(o))
	}
	return len(fresh)
}

func (s *Service) SpawnSystemAlert(ctx context.Context, kind string, payload map[string]any) {
	notice, ok := SystemAlertNotice(kind, payload)
	if !ok {
		return
	}
	if !ShouldPushSystemAlert(s.SettingEnabled(ctx, "ops"), s.hasSubs(ctx), s.UserIsPresent() || s.PhoneInForeground()) {
		return
	}
	fn := func(runCtx context.Context) { s.SendPlain(runCtx, notice) }
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-system-alert", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func (s *Service) ClearSchedWaitNotified() {
	s.schedWaitMu.Lock()
	defer s.schedWaitMu.Unlock()
	clear(s.schedWaitNotified)
}

func (s *Service) claimSchedWaitNotified(occurrenceID string) bool {
	s.schedWaitMu.Lock()
	defer s.schedWaitMu.Unlock()
	if s.schedWaitNotified[occurrenceID] {
		return false
	}
	s.schedWaitNotified[occurrenceID] = true
	return true
}

func (s *Service) pruneSchedWaitNotified(ctx context.Context, keep string) {
	if s.d.Store == nil {
		return
	}
	s.schedWaitMu.Lock()
	ids := make([]string, 0, len(s.schedWaitNotified))
	for id := range s.schedWaitNotified {
		if id != keep {
			ids = append(ids, id)
		}
	}
	s.schedWaitMu.Unlock()
	if len(ids) == 0 {
		return
	}
	idJSON, err := json.Marshal(ids)
	if err != nil {
		return
	}
	open := make(map[string]bool, len(ids))
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id FROM schedule_occurrences WHERE status IN ('pending','queued') AND id IN (SELECT value FROM json_each(?))", string(idJSON))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			open[id] = true
		}
		return rows.Err()
	}); err != nil {
		return
	}
	s.schedWaitMu.Lock()
	defer s.schedWaitMu.Unlock()
	for _, id := range ids {
		if !open[id] {
			delete(s.schedWaitNotified, id)
		}
	}
}

func (s *Service) SpawnScheduleBotUnavailablePush(ctx context.Context, code, name, reason, projectID, scheduleID, occurrenceID string) {
	if !s.SettingEnabled(ctx, "schedules") {
		return
	}
	s.pruneSchedWaitNotified(ctx, occurrenceID)
	if !s.claimSchedWaitNotified(occurrenceID) {
		return
	}
	payload := ScheduleBotUnavailablePayload(code, name, reason, projectID, scheduleID, occurrenceID)
	s.spawnBroadcast(ctx, payload)
}

type ScheduleTransition struct {
	ScheduleCode string
	ScheduleName string
	Outcome      string
	Status       string
	ProjectID    string
	ScheduleID   string
	OccurrenceID string
}

func (s *Service) SpawnSchedulePush(ctx context.Context, t ScheduleTransition) {
	fn := func(runCtx context.Context) {
		if !s.hasSubs(runCtx) {
			return
		}
		var tz string
		var started *string
		if s.d.Store != nil {
			_ = s.d.Store.Read(func(q db.CoreConn) error {
				return errors.Join(
					scanFirst(runCtx, q, "SELECT tz FROM schedules WHERE id = ?", t.ScheduleID, &tz),
					scanFirst(runCtx, q, "SELECT first_started_at FROM schedule_occurrences WHERE id = ?", t.OccurrenceID, &started),
				)
			})
		}
		now := s.d.Clock.Now().UTC()
		var dur *int64
		if started != nil {
			if st, ok := rstime.ParseRFC3339(*started); ok {
				ms := now.Sub(st.Instant).Milliseconds()
				dur = &ms
			}
		}
		payload := SchedulePayload(t.ScheduleCode, t.ScheduleName, t.Outcome, t.Status, now, tz, dur, t.ProjectID, t.ScheduleID, t.OccurrenceID)
		subject := s.configuredSubject(runCtx)
		bctx, cancel := context.WithTimeout(runCtx, BroadcastTimeout)
		defer cancel()
		s.Broadcast(bctx, subject, payload)
	}
	if s.d.Tasks != nil {
		s.d.Tasks.Go(context.WithoutCancel(ctx), "webpush-schedule", fn)
		return
	}
	fn(context.WithoutCancel(ctx))
}

func scanFirst(ctx context.Context, q db.CoreConn, query string, arg, dest any) error {
	rows, err := q.QueryContext(ctx, query, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return rows.Scan(db.StrictDests(dest)...)
	}
	return rows.Err()
}

func (s *Service) SpawnMeetingPush(ctx context.Context, bot, id string) {
	if s.SettingEnabled(ctx, "schedules") {
		s.spawnBroadcast(ctx, PlainPayload("即將開會", "到專案總管的對話中選擇是否自動加入", "meeting-"+bot+"-"+id, "/bots/"+bot))
	}
}

func (s *Service) SpawnMeetingGuestPush(ctx context.Context, bot, id string, atLead bool) {
	if !s.SettingEnabled(ctx, "schedules") {
		return
	}
	title, body, tag := "即將開會（訪客未開放）", "已勾選自動加入，但訪客無法加入，請開放訪客或手動處理", "meeting-"+bot+"-"+id
	if atLead {
		title, body, tag = "無法自動加入會議", "訪客無法加入，請開放訪客或手動處理", "meeting-guest-"+bot+"-"+id
	}
	s.spawnBroadcast(ctx, PlainPayload(title, body, tag, "/bots/"+bot))
}
