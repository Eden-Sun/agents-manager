package prompt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	NudgeText = "[來自 AG Man daemon] 重啟前你正在進行的工作被中斷了（重啟當下可能有工具還在跑，結果不明）。" +
		"請先確認上一個工具的實際結果，再接著把原本的工作做完。"
	NudgeCRIDPrefix = "resume-nudge:"
	NudgeIdleWait   = 10 * time.Second

	nudgeTranscriptTail = 512 * 1024
	localHost           = "local"

	priorRunSQL      = "SELECT state, agent_status, started_at, turn_error FROM runs WHERE bot_id = ? ORDER BY rowid DESC LIMIT 1"
	resumedRunSQL    = "SELECT resume_session_id, resume_outcome FROM runs WHERE id = ?"
	nudgeCountsSQL   = "SELECT (SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND status = 'queued'),\n                (SELECT COUNT(*) FROM turns WHERE run_id = ?)"
	recordedPathSQL  = "SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL AND transcript_path != ''\n          ORDER BY rowid DESC LIMIT 1"
	withdrawGoneRun  = "續行提示沒有送出：排它的那一次啟動已經不在了（之後又重啟過），接著做什麼交給使用者或 AGM。"
	withdrawMismatch = "續行提示沒有送出：這次接回的不是原本那段對話（CLI 開了新對話），新對話裡沒有「原本的工作」可以接著做。"
	withdrawUnverif  = "續行提示沒有送出：確認不了接回的是不是原本那段對話，不在不確定的對話裡叫它接著做。"
	withdrawNoHook   = "續行提示沒有送出：這顆 bot 沒有 hook 可以確認接回的是原本那段對話，不在不確定的對話裡叫它接著做。"
)

func WantsNudge(kind string, resumeNative bool, busy *string) bool {
	return kinds.Harness(kind) == "claude" && resumeNative && busy != nil && (*busy == "working" || *busy == "turn_in_flight")
}

func jsonLines(log string) []string {
	lines := strings.Split(log, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func EndsMidTool(log string) bool {
	lines := jsonLines(log)
	for i := len(lines) - 1; i >= 0; i-- {
		raw, err := serdejson.DecodeAny(lines[i])
		if err != nil {
			continue
		}
		v, _ := raw.(map[string]any)
		var content any
		hasContent := false
		if msg, ok := v["message"].(map[string]any); ok {
			content, hasContent = msg["content"]
		}
		has := func(kind string) bool {
			parts, ok := content.([]any)
			if !ok {
				return false
			}
			for _, p := range parts {
				if obj, ok := p.(map[string]any); ok {
					if t, ok := obj["type"].(string); ok && t == kind {
						return true
					}
				}
			}
			return false
		}
		typ, _ := v["type"].(string)
		_, contentIsString := content.(string)
		switch {
		case typ == "assistant" && has("tool_use"):
			return true
		case typ == "assistant" && (has("text") || (hasContent && contentIsString)):
			return false
		case typ == "user" && has("tool_result"):
			return true
		case typ == "user":
			if meta, ok := v["isMeta"].(bool); !ok || !meta {
				return false
			}
		}
	}
	return false
}

func AccountTranscript(configDir, recorded, session string) (string, bool) {
	parent := filepath.Dir(recorded)
	if parent == recorded || recorded == "" || !strings.ContainsAny(recorded, "/\\") {
		return "", false
	}
	key := filepath.Base(parent)
	if key == "/" || key == "." || key == ".." {
		return "", false
	}
	return filepath.Join(configDir, "projects", key, session+".jsonl"), true
}

type Grace interface {
	HoldOf(bot ports.BotID) (time.Time, bool)
}

type NudgeServices interface {
	IdentityConfigDir(ctx context.Context, host string, identity *string) (string, error)
	QueueNudge(ctx context.Context, conversationID, botID, text, clientRequestID, relayFrom string) (turnID string, err error)
	ScheduleQueueFlush(bot ports.BotID)
}

type Revoker interface {
	RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error)
}

type NudgeDeps struct {
	Store    *db.CoreStore
	Clock    ports.Clock
	Locks    ports.BotLock
	Tasks    ports.BgTasks
	Files    ports.LocalFS
	Grace    Grace
	Services NudgeServices
	Revoker  Revoker
	Manual   bool
}

type armed struct {
	runID     string
	idleSince *ports.MonoTime
}

type Nudger struct {
	d     NudgeDeps
	mu    sync.Mutex
	armed map[string]*armed
}

func NewNudger(d NudgeDeps) (*Nudger, error) {
	if d.Store == nil || d.Clock == nil || d.Locks == nil || d.Tasks == nil || d.Files == nil || d.Grace == nil || d.Services == nil || d.Revoker == nil {
		return nil, ErrMissingDeps
	}
	return &Nudger{d: d, armed: map[string]*armed{}}, nil
}

func (n *Nudger) stoppedOnPurpose(botID, startedAt string, turnError *string) (string, bool) {
	if turnError != nil && strings.TrimSpace(*turnError) != "" {
		return "the last turn was cut short by an API error (quota or otherwise)", true
	}
	started, ok := rstime.ParseRFC3339(startedAt)
	if !ok {
		return "", false
	}
	at, ok := n.d.Grace.HoldOf(ports.BotID(botID))
	if ok && (rstime.Time{Instant: at}).Compare(started) >= 0 {
		return "the user interrupted this run", true
	}
	return "", false
}

func (n *Nudger) read(fn func(q db.CoreConn) error) error { return n.d.Store.Read(fn) }

func (n *Nudger) BusyBeforeRestart(ctx context.Context, bot db.Bot, resumeNative bool) *string {
	working := "working"
	if !WantsNudge(bot.Kind, resumeNative, &working) {
		return nil
	}
	var run *db.Run
	if err := n.read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot.ID)
		return err
	}); err != nil {
		slog.Warn("could not read the run before the restart; no resume nudge", "bot", bot.Name, "error", err)
		return nil
	}
	if run == nil {
		return nil
	}
	var busy *string
	switch run.AgentStatus {
	case "working":
		busy = &working
	case "blocked":
	default:
		var t *db.Turn
		if err := n.read(func(q db.CoreConn) (err error) {
			t, err = db.InFlightTurn(ctx, q, run.ID)
			return err
		}); err != nil {
			slog.Warn("could not read the in-flight turn before the restart; no resume nudge", "bot", bot.Name, "error", err)
		} else if t != nil {
			v := "turn_in_flight"
			busy = &v
		}
	}
	if !WantsNudge(bot.Kind, resumeNative, busy) {
		return nil
	}
	if why, ok := n.stoppedOnPurpose(bot.ID, run.StartedAt, run.TurnError); ok {
		slog.Info("busy before the restart, but it was stopped on purpose; no resume nudge", "bot", bot.Name, "run", run.ID, "busy", *busy, "why", why)
		return nil
	}
	return busy
}

func (n *Nudger) PriorRunEndedBusy(ctx context.Context, bot db.Bot, resumeNative bool) *string {
	working := "working"
	if !WantsNudge(bot.Kind, resumeNative, &working) {
		return nil
	}
	var state, status, startedAt string
	var turnError *string
	var found bool
	if err := n.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, priorRunSQL, bot.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&state, &status, &startedAt, &turnError)...); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("could not read the previous run; no resume nudge", "bot", bot.Name, "error", err)
		return nil
	}
	if !found || state != "exited" || status != "working" {
		return nil
	}
	if why, ok := n.stoppedOnPurpose(bot.ID, startedAt, turnError); ok {
		slog.Info("the previous run died mid-work, but it was stopped on purpose; no resume nudge", "bot", bot.Name, "why", why)
		return nil
	}
	return &working
}

func (n *Nudger) ArmedRun(botID string) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	a, ok := n.armed[botID]
	if !ok {
		return "", false
	}
	return a.runID, true
}

func (n *Nudger) RetainBots(live []string) {
	keep := make(map[string]bool, len(live))
	for _, id := range live {
		keep[id] = true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id := range n.armed {
		if !keep[id] {
			delete(n.armed, id)
		}
	}
}

func (n *Nudger) disarm(botID, runID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if a, ok := n.armed[botID]; ok && a.runID == runID {
		delete(n.armed, botID)
	}
}

func (n *Nudger) Arm(ctx context.Context, bot db.Bot, runID, busy string) {
	if runID == "" {
		return
	}
	var sess, outcome *string
	var found bool
	_ = n.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, resumedRunSQL, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if rows.Scan(db.StrictDests(&sess, &outcome)...) == nil {
				found = true
			}
			return nil
		}
		return rows.Err()
	})
	resumed := found && (sess != nil || (outcome != nil && *outcome == "verified"))
	if !resumed {
		slog.Info("busy before the restart, but this start did not resume the old session; no resume nudge", "bot", bot.Name, "run", runID, "busy", busy)
		return
	}
	n.mu.Lock()
	n.armed[bot.ID] = &armed{runID: runID}
	n.mu.Unlock()
	slog.Info("resumed a claude that was busy before the restart; a nudge follows if it resumes verified, sits idle and the transcript ends on a killed tool", "bot", bot.Name, "run", runID, "busy", busy)
	n.schedule(bot.ID, 0)
}

func (n *Nudger) Poke(botID string) {
	if _, ok := n.ArmedRun(botID); ok {
		n.schedule(botID, 0)
	}
}

func (n *Nudger) schedule(botID string, delay time.Duration) {
	if n.d.Manual {
		return
	}
	n.d.Tasks.Go(context.Background(), "resume-nudge", func(ctx context.Context) {
		if delay > 0 && n.d.Clock.Sleep(ctx, delay) != nil {
			return
		}
		g, err := n.d.Locks.LockBot(ctx, ports.BotID(botID))
		if err != nil {
			return
		}
		defer g.Unlock()
		n.CheckAt(ctx, botID, n.d.Clock.MonoNow())
	})
}

type verdictKind int

const (
	verdictWait verdictKind = iota
	verdictCancel
	verdictIdle
)

func (n *Nudger) verdict(ctx context.Context, botID, runID string) (verdictKind, string) {
	var run *db.Run
	if err := n.read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil {
		return verdictWait, ""
	}
	if run == nil {
		return verdictCancel, "the run is gone"
	}
	switch run.State {
	case "running":
	case "starting":
		return verdictWait, ""
	default:
		return verdictCancel, "the run is no longer running"
	}
	switch {
	case run.ResumeOutcome != nil && *run.ResumeOutcome == "verified":
	case run.ResumeOutcome != nil:
		return verdictCancel, "the resume was not verified"
	case run.ResumeSessionID != nil:
		return verdictWait, ""
	default:
		return verdictCancel, "there is no hook to verify the resume"
	}
	if why, ok := n.stoppedOnPurpose(botID, run.StartedAt, run.TurnError); ok {
		return verdictCancel, why
	}
	switch run.AgentStatus {
	case "idle":
	case "working", "blocked":
		return verdictCancel, "the bot did not sit idle after the resume"
	default:
		return verdictWait, ""
	}
	conv, err := n.conversationID(ctx, botID)
	if err != nil {
		return verdictWait, ""
	}
	var queued, onRun int64
	if err := n.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, nudgeCountsSQL, conv, runID)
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
		return rows.Scan(db.StrictDests(&queued, &onRun)...)
	}); err != nil {
		return verdictWait, ""
	}
	switch {
	case queued == 0 && onRun == 0:
		return verdictIdle, ""
	case queued == 0:
		return verdictCancel, "another prompt was sent on this run"
	}
	return verdictCancel, "another prompt is queued"
}

func (n *Nudger) conversationID(ctx context.Context, botID string) (string, error) {
	return db.EnsureConversationID(ctx, n.d.Store, botID)
}

func (n *Nudger) CheckAt(ctx context.Context, botID string, now ports.MonoTime) bool {
	runID, ok := n.ArmedRun(botID)
	if !ok {
		return false
	}
	switch v, why := n.verdict(ctx, botID, runID); v {
	case verdictWait:
		return false
	case verdictCancel:
		n.disarm(botID, runID)
		slog.Info("resume nudge cancelled", "bot", botID, "run", runID, "why", why)
		return false
	case verdictIdle:
	}
	n.mu.Lock()
	a, ok := n.armed[botID]
	if !ok || a.runID != runID {
		n.mu.Unlock()
		return false
	}
	since := a.idleSince
	if since == nil {
		t := now
		a.idleSince = &t
	}
	n.mu.Unlock()
	if since == nil {
		n.schedule(botID, NudgeIdleWait)
		return false
	}
	if sinceMono(now, *since) < NudgeIdleWait {
		return false
	}
	n.disarm(botID, runID)
	var bot *db.Bot
	var run *db.Run
	if err := n.read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil || bot == nil || run == nil {
		return false
	}
	mid, why := n.transcriptEndsMidTool(ctx, *bot, *run)
	switch {
	case why != "":
		slog.Info("could not read the resumed transcript; no resume nudge", "bot", bot.Name, "run", runID, "why", why)
		return false
	case !mid:
		slog.Info("busy before the restart, but the transcript does not end on a killed tool; no resume nudge", "bot", bot.Name, "run", runID)
		return false
	}
	return n.queue(ctx, *bot, runID)
}

func (n *Nudger) transcriptEndsMidTool(ctx context.Context, bot db.Bot, run db.Run) (bool, string) {
	var host string
	if err := n.read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return false, err.Error()
	}
	if host != localHost {
		return false, fmt.Sprintf("the transcript is on %s, not readable from here", host)
	}
	session := strings.TrimSpace(str(run.NativeSessionID))
	if session == "" {
		return false, "the resumed run has no session id"
	}
	session = str(run.NativeSessionID)
	var recorded *string
	if err := n.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, recordedPathSQL, bot.ID, session)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var p string
			if err := rows.Scan(db.StrictDests(&p)...); err != nil {
				return err
			}
			recorded = &p
		}
		return rows.Err()
	}); err != nil {
		return false, err.Error()
	}
	if recorded == nil {
		return false, "no transcript path was ever recorded for this session"
	}
	config, err := n.d.Services.IdentityConfigDir(ctx, host, bot.Identity)
	if err != nil {
		return false, err.Error()
	}
	if bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		if idx := strings.Index(*recorded, "/projects/"); idx > 0 {
			config = (*recorded)[:idx]
		} else if runtime.GOOS == "windows" {
			if idx := strings.Index(*recorded, "\\projects\\"); idx > 0 {
				config = (*recorded)[:idx]
			}
		}
	}
	path, ok := AccountTranscript(config, *recorded, session)
	if !ok {
		return false, "the recorded transcript path has no cwd directory"
	}
	log, ok := transcriptread.ReadTail(ctx, n.d.Files, path, nudgeTranscriptTail)
	if !ok {
		return false, path + " is not readable"
	}
	return EndsMidTool(log), ""
}

func (n *Nudger) queue(ctx context.Context, bot db.Bot, runID string) bool {
	conv, err := n.conversationID(ctx, bot.ID)
	if err != nil {
		slog.Warn("no conversation for the resume nudge", "bot", bot.Name, "run", runID, "error", err)
		return false
	}
	turn, err := n.d.Services.QueueNudge(ctx, conv, bot.ID, NudgeText, NudgeCRIDPrefix+runID, agentrelay.DaemonSender)
	if err != nil {
		slog.Info("resume nudge not queued (another prompt is already queued, or the write failed)", "bot", bot.Name, "run", runID, "error", err)
		return false
	}
	slog.Info("resumed a claude that was killed mid-tool; queued a nudge to continue (2.1.281 no longer adds a hidden Continue)", "bot", bot.Name, "run", runID, "turn", turn)
	n.d.Services.ScheduleQueueFlush(ports.BotID(bot.ID))
	return true
}

func (n *Nudger) WithdrawUnlessResumed(ctx context.Context, turn db.Turn, run db.Run) (bool, error) {
	if turn.ClientRequestID == nil || !strings.HasPrefix(*turn.ClientRequestID, NudgeCRIDPrefix) {
		return false, nil
	}
	forRun := strings.TrimPrefix(*turn.ClientRequestID, NudgeCRIDPrefix)
	var why string
	switch {
	case forRun != run.ID:
		why = withdrawGoneRun
	case run.ResumeOutcome != nil && *run.ResumeOutcome == "verified":
		return false, nil
	case run.ResumeOutcome != nil && *run.ResumeOutcome == "mismatch":
		why = withdrawMismatch
	case run.ResumeOutcome != nil && *run.ResumeOutcome == "unverified":
		why = withdrawUnverif
	default:
		why = withdrawNoHook
	}
	if _, err := n.d.Revoker.RevokeQueuedTurn(ctx, ports.TurnID(turn.ID), why); err != nil {
		return false, err
	}
	slog.Info("withdrew the resume nudge: not a verified resume of the old session", "bot", run.BotID, "run", run.ID, "turn", turn.ID, "outcome", str(run.ResumeOutcome))
	return true, nil
}
