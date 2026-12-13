package prompt

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const ColdResumePending = "cold_resume_pending"

var ErrColdResumePending = errors.New(ColdResumePending)

const (
	coldResumeSettle = 250 * time.Millisecond

	reasonNoPane            = "no_pane"
	reasonReadUntrusted     = "read_not_visible_or_truncated"
	reasonCursorNotOnResume = "cursor_not_on_resume"
	reasonAuthorityChanged  = "run_host_session_or_pane_changed"
	reasonScreenChanged     = "screen_changed_between_reads"
	reasonStillShown        = "menu_still_shown_after_enter"
	reasonCursorStuck       = "cursor_did_not_move_after_down"

	giveUpCap = 256
	giveUpTTL = 24 * time.Hour

	PendingAlertAfter      = 60 * time.Second
	PendingObservationGap  = 30 * time.Second
	coldResumeStuckReason  = "claude_cold_resume_stuck"
	coldResumeStuckDetail  = "冷快取的 Resume 選單持續 60 秒未自動確認；daemon 保留待重試狀態，沒有重貼訊息。"
	coldResumeStuckAction  = "請檢查這顆 bot 的冷快取 Resume 選單與 run 狀態；確認後讓選單自行消失或由人處理。"
	supervisorRoleExistSQL = "SELECT EXISTS(SELECT 1 FROM supervisors WHERE bot_id = ?)"
	coldResumeIdleSQL      = "UPDATE runs SET agent_status='idle', agent_status_since=? WHERE id=? AND state='running' AND agent_status IN ('blocked','unknown')"
)

type pendingRun struct {
	botID    string
	since    ports.MonoTime
	lastSeen ports.MonoTime
	alerted  bool
}

type pendingRuns map[string]*pendingRun

func sinceMono(now, then ports.MonoTime) time.Duration {
	if now < then {
		return 0
	}
	return time.Duration(now - then)
}

func (p pendingRuns) observe(runID, botID string, now ports.MonoTime) bool {
	for id, e := range p {
		if sinceMono(now, e.lastSeen) > giveUpTTL {
			delete(p, id)
		}
	}
	p.clearOtherRuns(botID, runID)
	if e, ok := p[runID]; ok {
		if sinceMono(now, e.lastSeen) > PendingObservationGap {
			e.since = now
		}
		e.lastSeen = now
		return !e.alerted && sinceMono(now, e.since) >= PendingAlertAfter
	}
	if len(p) >= giveUpCap {
		oldest, found := "", false
		var at ports.MonoTime
		for _, id := range sortedKeys(p) {
			if !found || p[id].since < at {
				oldest, at, found = id, p[id].since, true
			}
		}
		delete(p, oldest)
	}
	p[runID] = &pendingRun{botID: botID, since: now, lastSeen: now}
	return false
}

func sortedKeys(p pendingRuns) []string {
	ids := make([]string, 0, len(p))
	for id := range p {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (p pendingRuns) markAlerted(runID string) {
	if e, ok := p[runID]; ok {
		e.alerted = true
	}
}

func (p pendingRuns) clearOtherRuns(botID, runID string) {
	for id, e := range p {
		if e.botID == botID && id != runID {
			delete(p, id)
		}
	}
}

type giveUpKey struct {
	run    string
	reason string
}

type giveUps map[giveUpKey]ports.MonoTime

func (g giveUps) firstTime(runID, reason string, now ports.MonoTime) bool {
	key := giveUpKey{runID, reason}
	if at, ok := g[key]; ok {
		if sinceMono(now, at) <= giveUpTTL {
			return false
		}
		delete(g, key)
	}
	if len(g) >= giveUpCap {
		var oldest giveUpKey
		found := false
		var at ports.MonoTime
		for k, t := range g {
			if !found || t < at || (t == at && (k.run < oldest.run || (k.run == oldest.run && k.reason < oldest.reason))) {
				oldest, at, found = k, t, true
			}
		}
		delete(g, oldest)
	}
	g[key] = now
	return true
}

type ResumeMenuDeps struct {
	Store *db.CoreStore
	Clock ports.Clock
	Hosts Hosts
	Runs  Runs
	Fast  bool
}

type ResumeMenu struct {
	d ResumeMenuDeps

	mu      sync.Mutex
	pending pendingRuns
	gaveUp  giveUps

	beforeKey        func(runID string)
	onStartEmptyRead func(runID string)
}

func NewResumeMenu(d ResumeMenuDeps) (*ResumeMenu, error) {
	if d.Store == nil || d.Clock == nil || d.Hosts == nil || d.Runs == nil {
		return nil, ErrMissingDeps
	}
	return &ResumeMenu{d: d, pending: pendingRuns{}, gaveUp: giveUps{}}, nil
}

func (m *ResumeMenu) withPending(fn func(pendingRuns)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m.pending)
}

func (m *ResumeMenu) bot(ctx context.Context, id string) (bot *db.Bot, err error) {
	err = m.d.Store.Read(func(q db.CoreConn) error {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (m *ResumeMenu) activeRun(ctx context.Context, botID string) (run *db.Run, err error) {
	err = m.d.Store.Read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func (m *ResumeMenu) botHost(ctx context.Context, botID string) (host string, err error) {
	err = m.d.Store.Read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func expectedSession(run db.Run) *string {
	if run.NativeSessionID != nil {
		return run.NativeSessionID
	}
	return run.ResumeSessionID
}

func (m *ResumeMenu) current(ctx context.Context, run db.Run, c Client) (bool, error) {
	bot, err := m.bot(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if bot == nil || kinds.Harness(bot.Kind) != "claude" {
		return false, nil
	}
	if !m.d.Hosts.IsCurrent(ctx, c.Fence()) {
		return false, nil
	}
	now, err := m.activeRun(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if now == nil {
		return false, nil
	}
	host, err := m.botHost(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if now.ID != run.ID || (now.State != "starting" && now.State != "running") ||
		!eqPtr(now.PaneID, run.PaneID) || !eqPtr(now.HerdrSession, run.HerdrSession) || host != string(c.Fence().HostID) {
		return false, nil
	}
	expected := expectedSession(run)
	if expected != nil && now.NativeSessionID != nil && *expected != *now.NativeSessionID {
		return false, nil
	}
	agent, err := c.AgentGet(ctx, str(run.PaneID))
	if err != nil {
		return false, err
	}
	if expected != nil && agent != nil {
		if actual := lcaux.HerdrSessionID(*agent); actual != nil && *expected != *actual {
			return false, nil
		}
	}
	if m.d.Runs.PaneTargetStale(ctx, c, *now) {
		return false, nil
	}
	return m.d.Hosts.IsCurrent(ctx, c.Fence()), nil
}

func (m *ResumeMenu) AcceptIfShown(ctx context.Context, run db.Run) (bool, error) {
	c, err := m.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		m.withPending(func(p pendingRuns) { delete(p, run.ID) })
		return false, err
	}
	return m.AcceptOn(ctx, run, c)
}

func (m *ResumeMenu) AcceptOn(ctx context.Context, run db.Run, c Client) (bool, error) {
	observedPending := false
	ok, err := m.acceptInner(ctx, run, c, &observedPending)
	if !observedPending {
		m.withPending(func(p pendingRuns) { delete(p, run.ID) })
	}
	return ok, err
}

func (m *ResumeMenu) FirstGiveUp(runID, reason string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gaveUp.firstTime(runID, reason, m.d.Clock.MonoNow())
}

func (m *ResumeMenu) giveUp(run db.Run, reason string) error {
	if m.FirstGiveUp(run.ID, reason) {
		slog.Warn("冷快取的 Resume 選單沒有自動確認，保持 cold_resume_pending", "run", run.ID, "bot", run.BotID, "reason", reason)
	}
	return ErrColdResumePending
}

func (m *ResumeMenu) giveUpAfterObservation(ctx context.Context, run db.Run, bot db.Bot, c Client, reason string, observedMenu bool, observedPending *bool) error {
	e := m.giveUp(run, reason)
	if observedMenu {
		if cur, err := m.current(ctx, run, c); err == nil && cur {
			return m.observePending(ctx, run, bot, e, observedPending)
		}
	}
	m.withPending(func(p pendingRuns) { delete(p, run.ID) })
	return e
}

func (m *ResumeMenu) observePending(ctx context.Context, run db.Run, bot db.Bot, e error, observedPending *bool) error {
	*observedPending = true
	now := m.d.Clock.MonoNow()
	var alert bool
	m.withPending(func(p pendingRuns) { alert = p.observe(run.ID, run.BotID, now) })
	if !alert {
		return e
	}
	var patrol bool
	err := m.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, supervisorRoleExistSQL, run.BotID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var found int64
		if rows.Next() {
			if err := rows.Scan(&found); err != nil {
				return err
			}
		}
		patrol = found != 0
		return rows.Err()
	})
	if err != nil {
		slog.Warn("could not identify the patrol role for a cold resume alert", "run", run.ID, "error", err)
		return e
	}
	payload := map[string]any{
		"source":   "daemon",
		"reason":   coldResumeStuckReason,
		"subject":  bot.Name,
		"bot_id":   bot.ID,
		"bot_name": bot.Name,
		"run_id":   run.ID,
		"detail":   coldResumeStuckDetail,
		"action":   coldResumeStuckAction,
	}
	if patrol {
		payload["to_role"] = "responder"
	}
	key := "ops_alert:daemon:" + coldResumeStuckReason + ":" + run.ID
	botID := bot.ID
	if _, _, err := supervisorinbox.PushInbox(ctx, m.d.Store, key, "ops_alert", nil, &botID, nil, payload); err != nil {
		slog.Warn("could not queue the cold resume ops_alert", "run", run.ID, "error", err)
		return e
	}
	m.withPending(func(p pendingRuns) { p.markAlerted(run.ID) })
	return e
}

func sameFrame(a, b PaneRead) bool {
	return a.PaneID == b.PaneID && a.Source == b.Source && a.Truncated == b.Truncated && a.Text == b.Text
}

func resumeMenuFrame(text string) string {
	lines := strings.Split(composer.StripANSI(text), "\n")
	for i, line := range lines {
		row := strings.TrimSpace(line)
		row = strings.TrimSpace(strings.TrimPrefix(row, "❯"))
		if strings.HasPrefix(row, "1.") || strings.HasPrefix(row, "2.") || strings.HasPrefix(row, "3.") {
			lines[i] = row
		}
	}
	return strings.Join(lines, "\n")
}

func (m *ResumeMenu) acceptInner(ctx context.Context, run db.Run, c Client, observedPending *bool) (bool, error) {
	bot, err := m.bot(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if bot == nil || kinds.Harness(bot.Kind) != "claude" {
		return false, nil
	}
	m.withPending(func(p pendingRuns) { p.clearOtherRuns(run.BotID, run.ID) })
	if run.PaneID == nil {
		return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonNoPane, false, observedPending)
	}
	pane := *run.PaneID
	answered, seen := false, false
	var expectedChoice *tuiprompts.ResumeChoice
	previousChoice := tuiprompts.ResumeUnfocused
	previousFrame := ""
	for range 4 {
		read, err := c.PaneRead(ctx, pane, "visible", 80)
		if err != nil {
			return false, err
		}
		choice, shown := tuiprompts.ColdResumeChoice(read.Text)
		if !shown {
			if expectedChoice != nil {
				return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonScreenChanged, false, observedPending)
			}
			if seen {
				if err := m.markIdleAfterMenu(ctx, run, c, read.Text); err != nil {
					return false, err
				}
			}
			return seen, nil
		}
		seen = true
		if read.PaneID != pane || read.Source != "visible" || read.Truncated {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonReadUntrusted, false, observedPending)
		}
		if answered {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonStillShown, true, observedPending)
		}
		if expectedChoice != nil && choice != *expectedChoice {
			reason := reasonScreenChanged
			if choice == previousChoice {
				reason = reasonCursorStuck
			}
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reason, true, observedPending)
		}
		if expectedChoice != nil && resumeMenuFrame(read.Text) != previousFrame {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonScreenChanged, true, observedPending)
		}
		key := ""
		switch choice {
		case tuiprompts.ResumeResume, tuiprompts.ResumeDontAskAgain:
			key = "enter"
		case tuiprompts.ResumeSummary, tuiprompts.ResumeFullSession:
			key = "down"
		case tuiprompts.ResumeNewConversation, tuiprompts.ResumeUnfocused:
			fallthrough
		default:
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonCursorNotOnResume, true, observedPending)
		}
		if m.beforeKey != nil {
			m.beforeKey(run.ID)
		}
		if cur, err := m.current(ctx, run, c); err != nil {
			return false, err
		} else if !cur {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonAuthorityChanged, false, observedPending)
		}
		latest, err := c.PaneRead(ctx, pane, "visible", 80)
		if err != nil {
			return false, err
		}
		if !sameFrame(read, latest) {
			_, latestMenu := tuiprompts.ColdResumeChoice(latest.Text)
			latestMenu = latestMenu && latest.PaneID == pane && latest.Source == "visible" && !latest.Truncated
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonScreenChanged, latestMenu, observedPending)
		}
		if cur, err := m.current(ctx, run, c); err != nil {
			return false, err
		} else if !cur {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonAuthorityChanged, false, observedPending)
		}
		var sendErr error
		ran, err := m.d.Hosts.RunIfCurrent(ctx, c.Fence(), func(ctx context.Context) error {
			sendErr = c.PaneSendKeys(ctx, pane, []string{key})
			return sendErr
		})
		if !ran {
			return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonAuthorityChanged, false, observedPending)
		}
		if sendErr != nil {
			return false, sendErr
		}
		if err != nil {
			return false, err
		}
		answered = key == "enter"
		expectedChoice = nil
		if key == "down" {
			previousChoice = choice
			previousFrame = resumeMenuFrame(latest.Text)
			next := tuiprompts.ResumeFullSession
			if choice == tuiprompts.ResumeFullSession {
				next = tuiprompts.ResumeDontAskAgain
			}
			expectedChoice = &next
		}
		if err := m.d.Clock.Sleep(ctx, paneSettle(coldResumeSettle, m.d.Fast)); err != nil {
			return false, err
		}
	}
	return false, m.giveUpAfterObservation(ctx, run, *bot, c, reasonStillShown, seen, observedPending)
}

func (m *ResumeMenu) markIdleAfterMenu(ctx context.Context, run db.Run, c Client, text string) error {
	cur, err := m.current(ctx, run, c)
	if err != nil {
		return err
	}
	if !cur || tuiprompts.AwaitsMenuChoice(text) || composer.BoxStateFor("claude", text) != composer.BoxEmpty {
		return nil
	}
	return m.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, coldResumeIdleSQL, db.Now(), run.ID)
		return err
	})
}

func StartupStatus(kind, screen string, reported herdr.AgentStatus) herdr.AgentStatus {
	if (kind == "claude" || kind == kinds.MuseClaude) {
		if _, ok := tuiprompts.ColdResumeChoice(screen); ok {
			return herdr.StatusUnknown
		}
	}
	return reported
}

func (m *ResumeMenu) AfterStart(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus {
	if (kind != "claude" && kind != kinds.MuseClaude) {
		return reported
	}
	var run *db.Run
	if err := m.d.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil || run == nil {
		return reported
	}
	if run.ResumeSessionID == nil && run.ResumeOutcome == nil {
		return reported
	}
	c, err := m.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		m.withPending(func(p pendingRuns) { delete(p, runID) })
		return herdr.StatusUnknown
	}
	if expected != nil && !expected.SameAuthority(c.Fence()) {
		return herdr.StatusUnknown
	}
	if run.PaneID == nil {
		return herdr.StatusUnknown
	}
	pane := *run.PaneID
	stable, resumed := 0, false
	for range 12 {
		if m.d.Clock.Sleep(ctx, paneSettle(coldResumeSettle, m.d.Fast)) != nil {
			return herdr.StatusUnknown
		}
		read, err := c.PaneRead(ctx, pane, "visible", 80)
		if err != nil || read.PaneID != pane || read.Source != "visible" || read.Truncated {
			return herdr.StatusUnknown
		}
		if _, menu := tuiprompts.ColdResumeChoice(read.Text); menu && StartupStatus(kind, read.Text, reported) == herdr.StatusUnknown {
			if _, err := m.AcceptOn(ctx, *run, c); err != nil {
				return herdr.StatusUnknown
			}
			resumed, stable = true, 0
			continue
		}
		if composer.BoxStateFor(kind, read.Text) == composer.BoxEmpty {
			if m.onStartEmptyRead != nil {
				m.onStartEmptyRead(run.ID)
			}
			stable++
			if stable >= 4 {
				if cur, err := m.current(ctx, *run, c); err != nil || !cur {
					return herdr.StatusUnknown
				}
				if resumed {
					return herdr.StatusIdle
				}
				return reported
			}
		} else {
			stable = 0
			if tuiprompts.AwaitsMenuChoice(read.Text) {
				return reported
			}
		}
	}
	return herdr.StatusUnknown
}
