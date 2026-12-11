package surveydismiss

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	ReasonScreenChanged   = "survey_screen_changed_or_unreadable_before_key"
	ReasonAuthorityChange = "survey_run_host_session_or_pane_changed"
	ReasonSendFailed      = "survey_send_keys_failed"
	ReasonKeyNotTaken     = "survey_key_not_taken"
	ReasonZeroTyped       = "survey_zero_typed_into_composer"
)

const (
	Settle            = 700 * time.Millisecond
	MountGrace        = 900 * time.Millisecond
	MaxStrayCleanups  = 2
	surveyReadLines   = 80
	surveyReadVisible = "visible"
)

type Client interface {
	PaneRead(ctx context.Context, pane, source string, lines uint32) (herdr.PaneRead, error)
	PaneSendKeys(ctx context.Context, pane string, keys []string) error
	SocketPath() string
}

type Routes interface {
	SessionForRun(ctx context.Context, run db.Run) (string, bool)
	ClientForSession(ctx context.Context, host, session string) (Client, bool)
}

type Deps struct {
	Store       *db.CoreStore
	Routes      Routes
	FirstGiveUp func(runID, reason string) bool
	Sleep       func(ctx context.Context, d time.Duration)
	PaneSettle  func(d time.Duration) time.Duration
	Race        func(ctx context.Context, point, runID string)
}

type Dismisser struct {
	d            Deps
	mu           sync.Mutex
	fingerprints map[string]tuiprompts.SurveyFingerprintState
}

func New(d Deps) (*Dismisser, error) {
	if d.Store == nil || d.Routes == nil || d.FirstGiveUp == nil {
		return nil, errors.New("surveydismiss: missing dependency")
	}
	if d.Sleep == nil {
		d.Sleep = sleep
	}
	if d.PaneSettle == nil {
		d.PaneSettle = func(x time.Duration) time.Duration { return x }
	}
	if d.Race == nil {
		d.Race = func(context.Context, string, string) {}
	}
	return &Dismisser{d: d, fingerprints: map[string]tuiprompts.SurveyFingerprintState{}}, nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

type target struct {
	run     db.Run
	pane    string
	host    string
	session string
	socket  string
	client  Client
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameSurveyRun(expected, current db.Run) bool {
	return current.State == "running" && current.ID == expected.ID && current.BotID == expected.BotID &&
		eqPtr(current.PaneID, expected.PaneID) && eqPtr(current.HerdrSession, expected.HerdrSession) &&
		eqPtr(current.NativeSessionID, expected.NativeSessionID) && eqPtr(current.TranscriptPath, expected.TranscriptPath)
}

func (s *Dismisser) currentTarget(ctx context.Context, expected db.Run) (*target, bool) {
	var current *db.Run
	var host string
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		if current, err = db.ActiveRun(ctx, q, expected.BotID); err != nil || current == nil {
			return err
		}
		host, err = db.BotHost(ctx, q, current.BotID)
		return err
	}); err != nil || current == nil || !sameSurveyRun(expected, *current) || current.PaneID == nil {
		return nil, false
	}
	session, ok := s.d.Routes.SessionForRun(ctx, *current)
	if !ok {
		return nil, false
	}
	client, ok := s.d.Routes.ClientForSession(ctx, host, session)
	if !ok {
		return nil, false
	}
	return &target{run: *current, pane: *current.PaneID, host: host, session: session, socket: client.SocketPath(), client: client}, true
}

func (s *Dismisser) targetIsCurrent(ctx context.Context, t *target) bool {
	cur, ok := s.currentTarget(ctx, t.run)
	return ok && cur.host == t.host && cur.session == t.session && cur.socket == t.socket && cur.pane == t.pane
}

func (t *target) read(ctx context.Context) (herdr.PaneRead, bool) {
	r, err := t.client.PaneRead(ctx, t.pane, surveyReadVisible, surveyReadLines)
	return r, err == nil
}

func (t *target) authentic(r herdr.PaneRead) bool {
	return r.PaneID == t.pane && r.Source == surveyReadVisible && !r.Truncated
}

func (t *target) readActionable(ctx context.Context, expected *herdr.PaneRead) (herdr.PaneRead, bool) {
	r, ok := t.read(ctx)
	if !ok || !t.authentic(r) || !tuiprompts.IsFeedbackSurvey(r.Text) || !tuiprompts.SurveyComposerIsIdle(r.Text) {
		return herdr.PaneRead{}, false
	}
	if expected != nil && r.Text != expected.Text {
		return herdr.PaneRead{}, false
	}
	return r, true
}

func (s *Dismisser) RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.fingerprints {
		if !keep[id] {
			delete(s.fingerprints, id)
		}
	}
}

func (s *Dismisser) release(runID string, fp uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.fingerprints[runID]; ok && st.Fingerprint == fp {
		delete(s.fingerprints, runID)
	}
}

func (s *Dismisser) put(runID string, st tuiprompts.SurveyFingerprintState) {
	s.mu.Lock()
	s.fingerprints[runID] = st
	s.mu.Unlock()
}

func (s *Dismisser) warnGiveUp(run db.Run, reason string) {
	if s.d.FirstGiveUp(run.ID, reason) {
		slog.Warn("claude 滿意度問卷沒有自動關閉，下一輪巡檢重新判斷", "run", run.ID, "bot", run.BotID, "reason", reason)
	}
}

func (s *Dismisser) botKind(ctx context.Context, id string) string {
	var bot *db.Bot
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	}); err != nil || bot == nil {
		return ""
	}
	return bot.Kind
}

func (s *Dismisser) DismissSurveyIfShown(ctx context.Context, run db.Run) {
	s.DismissIfSurvey(ctx, run)
}

func (s *Dismisser) dismissAgy(ctx context.Context, run db.Run) bool {
	t, ok := s.currentTarget(ctx, run)
	if !ok {
		return false
	}
	r, ok := t.read(ctx)
	if !ok || !t.authentic(r) || !agySurveyOpen(r.Text) {
		return false
	}
	again, ok := t.read(ctx)
	if !ok || !t.authentic(again) || !agySurveyOpen(again.Text) || !s.targetIsCurrent(ctx, t) {
		return false
	}
	if err := t.client.PaneSendKeys(ctx, t.pane, []string{"0"}); err != nil {
		slog.Warn("agy 回饋問卷送 0 失敗", "run", run.ID, "error", err)
		return false
	}
	s.d.Sleep(ctx, s.d.PaneSettle(Settle))
	if after, ok := t.read(ctx); ok && t.authentic(after) && strayZeroAfter(after.Text, "") && s.targetIsCurrent(ctx, t) {
		if err := t.client.PaneSendKeys(ctx, t.pane, []string{"backspace"}); err != nil {
			slog.Warn("agy 回饋問卷：輸入列留下的 0 清不掉", "run", run.ID, "error", err)
		}
	}
	slog.Info("agy 回饋問卷：自動選 0（Skip）", "run", run.ID, "bot", run.BotID)
	return true
}

func agySurveyOpen(screen string) bool {
	_, _, ok := agyscreen.FeedbackSurveySpan(screen)
	return ok
}

func strayZeroAfter(screen, typed string) bool {
	c, ok := composer.ComposerTextWhole("agy", screen)
	return ok && c == typed+"0"
}

func (s *Dismisser) clearStrayZero(ctx context.Context, run db.Run, t *target, strayCleanups uint8) (uint64, bool) {
	r, ok := t.read(ctx)
	if !ok || !t.authentic(r) || !tuiprompts.StrayZeroUnderSurvey(r.Text) {
		return 0, false
	}
	s.d.Race(ctx, "survey_before_backspace", run.ID)
	again, ok := t.read(ctx)
	if !ok || !t.authentic(again) || again.Text != r.Text || !s.targetIsCurrent(ctx, t) {
		s.warnGiveUp(run, ReasonScreenChanged)
		return 0, false
	}
	if err := t.client.PaneSendKeys(ctx, t.pane, []string{"backspace"}); err != nil {
		slog.Warn("claude 滿意度問卷：輸入列留下的 0 清不掉", "run", run.ID, "error", err)
		return 0, false
	}
	s.d.Sleep(ctx, s.d.PaneSettle(Settle))
	text := r.Text
	if after, ok := t.read(ctx); ok {
		text = after.Text
	}
	fp := tuiprompts.SurveyFingerprint(text)
	s.put(run.ID, tuiprompts.SurveyFingerprintState{Fingerprint: fp, StrayCleanups: min(strayCleanups, 254) + 1})
	slog.Warn("claude 滿意度問卷：0 沒被問卷吃掉、落進輸入列，已用 backspace 清掉", "run", run.ID, "bot", run.BotID)
	return fp, true
}

func (s *Dismisser) DismissIfSurvey(ctx context.Context, run db.Run) bool {
	if s.botKind(ctx, run.BotID) == "agy" {
		return s.dismissAgy(ctx, run)
	}
	t, ok := s.currentTarget(ctx, run)
	if !ok {
		return false
	}
	r, ok := t.readActionable(ctx, nil)
	if !ok {
		s.mu.Lock()
		delete(s.fingerprints, run.ID)
		s.mu.Unlock()
		return false
	}
	fp := tuiprompts.SurveyFingerprint(r.Text)
	var first, seen, complete bool
	var stray uint8
	s.mu.Lock()
	if st, ok := s.fingerprints[run.ID]; ok && st.Fingerprint == fp {
		seen, complete, stray = true, st.AttemptComplete, st.StrayCleanups
	} else {
		prev, had := s.fingerprints[run.ID]
		first, stray = !had, prev.StrayCleanups
		s.fingerprints[run.ID] = tuiprompts.SurveyFingerprintState{Fingerprint: fp, StrayCleanups: stray}
	}
	if stray >= MaxStrayCleanups {
		st := s.fingerprints[run.ID]
		st.AttemptComplete = true
		s.fingerprints[run.ID] = st
		s.mu.Unlock()
		s.warnGiveUp(run, ReasonZeroTyped)
		return false
	}
	s.mu.Unlock()
	if seen {
		if tuiprompts.DaemonDismissesSurvey() && complete {
			s.warnGiveUp(run, ReasonKeyNotTaken)
		}
		return false
	}
	if !tuiprompts.DaemonDismissesSurvey() {
		if first {
			slog.Warn("claude 滿意度問卷：偵測到但不自動按鍵（PRESS_KEYS_ON_SURVEY 關著，#485）。請人處理", "run", run.ID, "bot", run.BotID, "pane", t.pane)
		}
		return false
	}
	slog.Info("claude 滿意度問卷：自動選 0（Dismiss）", "run", run.ID, "bot", run.BotID)
	s.d.Race(ctx, "survey_before_first_key", run.ID)
	s.d.Sleep(ctx, s.d.PaneSettle(MountGrace))
	wasCurrent := s.targetIsCurrent(ctx, t)
	finalOK := false
	if wasCurrent {
		_, finalOK = t.readActionable(ctx, &r)
	}
	if !finalOK || !s.targetIsCurrent(ctx, t) {
		s.release(run.ID, fp)
		reason := ReasonAuthorityChange
		if wasCurrent && !finalOK {
			reason = ReasonScreenChanged
		}
		s.warnGiveUp(run, reason)
		return false
	}
	if err := t.client.PaneSendKeys(ctx, t.pane, []string{"0"}); err != nil {
		s.release(run.ID, fp)
		slog.Warn("問卷送 0 失敗", "run", run.ID, "error", err, "reason", ReasonSendFailed)
		return false
	}
	s.d.Race(ctx, "survey_after_zero", run.ID)
	s.d.Sleep(ctx, Settle)
	attempted := fp
	if cleaned, ok := s.clearStrayZero(ctx, run, t, stray); ok {
		attempted = cleaned
	} else if s.targetIsCurrent(ctx, t) {
		if second, ok := t.readActionable(ctx, nil); ok {
			secondFP := tuiprompts.SurveyFingerprint(second.Text)
			s.put(run.ID, tuiprompts.SurveyFingerprintState{Fingerprint: secondFP, StrayCleanups: stray})
			attempted = secondFP
			s.d.Race(ctx, "survey_before_enter", run.ID)
			finalOK := false
			if s.targetIsCurrent(ctx, t) {
				_, finalOK = t.readActionable(ctx, &second)
			}
			if finalOK && s.targetIsCurrent(ctx, t) {
				_ = t.client.PaneSendKeys(ctx, t.pane, []string{"enter"})
			} else {
				s.release(run.ID, secondFP)
				s.warnGiveUp(run, ReasonScreenChanged)
			}
		}
	}
	s.mu.Lock()
	if st, ok := s.fingerprints[run.ID]; ok && st.Fingerprint == attempted {
		st.AttemptComplete = true
		s.fingerprints[run.ID] = st
	}
	s.mu.Unlock()
	return true
}
