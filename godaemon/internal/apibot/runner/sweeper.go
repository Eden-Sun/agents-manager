package runner

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	SweepInterval    = 60 * time.Second
	UnknownStaleSecs = int64(300)
)

type SweepReport struct {
	AbandonedCheckpoints int
	ReservedTimeouts     int
	StaleUnknowns        int
}

type StuckInfo struct {
	Reason  string
	Message string
}

type StuckBotEntry struct {
	BotID   string `json:"bot_id"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type SweeperEnv interface {
	ShuttingDown() bool
	HasLiveTurn(botID string) bool
	RemoveSessionCursor(botID, sessionID string)
	TurnTimeoutSecs(ctx context.Context) uint64
	StartupGateReady() bool
	ExplicitRetireQuarantined(botID string) bool
}

type Sweeper struct {
	Store *db.CoreStore
	Env   SweeperEnv
	Clock ports.Clock
}

var errSkip = errors.New("skip")

func cmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func (s *Sweeper) Loop(ctx context.Context) {
	for {
		if err := s.Clock.Sleep(ctx, SweepInterval); err != nil {
			return
		}
		s.tick(ctx)
	}
}

func (s *Sweeper) tick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("API bot sweeper iteration panicked")
		}
	}()
	if _, err := s.SweepOnce(ctx); err != nil {
		slog.Warn("API bot sweeper iteration failed", "error", err)
	}
}

func (s *Sweeper) SweepOnce(ctx context.Context) (SweepReport, error) {
	var report SweepReport
	if s.Env.ShuttingDown() {
		return report, nil
	}
	if err := s.sweepAbandonedPendingCheckpoints(ctx, &report); err != nil {
		return report, err
	}
	if err := s.sweepReservedAttemptsExceedingHardDeadline(ctx, &report); err != nil {
		return report, err
	}
	if err := s.sweepStaleUnknownAttempts(ctx, &report); err != nil {
		return report, err
	}
	return report, nil
}

type sessionRow struct {
	id, botID                 string
	ownerRun, ownerTurn       *string
	generation, revision      int64
	checkpointJSON, updatedAt string
	createdAt                 string
}

func (s *Sweeper) sweepAbandonedPendingCheckpoints(ctx context.Context, report *SweepReport) error {
	var sessions []sessionRow
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx,
			"SELECT s.id, s.bot_id, s.owner_run_id, s.owner_turn_id, s.generation, s.revision, s.checkpoint_json FROM api_bot_sessions s JOIN bots b ON b.id = s.bot_id WHERE b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL AND s.retired_at IS NULL")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r sessionRow
			if err := rows.Scan(&r.id, &r.botID, &r.ownerRun, &r.ownerTurn, &r.generation, &r.revision, &r.checkpointJSON); err != nil {
				return err
			}
			sessions = append(sessions, r)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, sess := range sessions {
		if err := s.sweepAbandonedSession(ctx, sess, report); err != nil {
			return err
		}
	}
	return nil
}

func decodeObject(raw string) (map[string]any, bool) {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return nil, false
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

func pendingFlags(val map[string]any) (apiPending, toolPending bool) {
	apiPending = val["api_pending"] == true
	toolPending = val["tool_pending"] != nil
	return
}

func (s *Sweeper) ownerTurnActive(ctx context.Context, sess sessionRow) (bool, error) {
	if sess.ownerTurn == nil {
		return false, nil
	}
	var status string
	var runID, runState *string
	var found bool
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT t.status, t.run_id, r.state FROM turns t LEFT JOIN runs r ON r.id = t.run_id WHERE t.id = ?", *sess.ownerTurn)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(&status, &runID, &runState)
		}
		return rows.Err()
	})
	if err != nil || !found {
		return false, err
	}
	turnActive := status == "queued" || status == "in_flight"
	runActive := runState != nil && (*runState == "starting" || *runState == "running")
	return turnActive && runActive && ptrEqual(runID, sess.ownerRun), nil
}

func (s *Sweeper) sweepAbandonedSession(ctx context.Context, sess sessionRow, report *SweepReport) error {
	val, ok := decodeObject(sess.checkpointJSON)
	if !ok {
		return nil
	}
	apiPending, toolPending := pendingFlags(val)
	if !apiPending && !toolPending {
		return nil
	}
	active, err := s.ownerTurnActive(ctx, sess)
	if err != nil {
		return err
	}
	if active || s.Env.HasLiveTurn(sess.botID) {
		return nil
	}
	wrote := false
	err = s.Store.Write(ctx, func(q db.CoreConn) error {
		wrote = false
		now := db.Now()
		type attempt struct {
			id   string
			turn *string
		}
		var attempts []attempt
		if err := collect(ctx, q, "SELECT id, turn_id FROM api_bot_attempts WHERE session_id = ? AND state = 'reserved'", []any{sess.id}, func(scan func(...any) error) error {
			var a attempt
			if err := scan(&a.id, &a.turn); err != nil {
				return err
			}
			attempts = append(attempts, a)
			return nil
		}); err != nil {
			return err
		}
		for _, a := range attempts {
			hasResponse := false
			if a.turn != nil {
				hasResponse, _ = assistantTranscriptExists(ctx, q, *a.turn)
			}
			newState := "unknown"
			if hasResponse {
				newState = "recorded"
			}
			if _, err := q.ExecContext(ctx, "UPDATE api_bot_attempts SET state = ?, finished_at = COALESCE(finished_at, ?) WHERE id = ? AND state = 'reserved'", newState, now, a.id); err != nil {
				return err
			}
			slog.Warn("API bot sweeper closed reserved attempt on ended owner turn", "attempt_id", a.id, "bot_id", sess.botID, "state", newState)
		}
		var receiptTurns []string
		if err := collect(ctx, q, "SELECT turn_id, state FROM api_bot_join_receipts WHERE session_id = ? AND state = 'pending'", []any{sess.id}, func(scan func(...any) error) error {
			var turn, state string
			if err := scan(&turn, &state); err != nil {
				return err
			}
			receiptTurns = append(receiptTurns, turn)
			return nil
		}); err != nil {
			return err
		}
		for _, turn := range receiptTurns {
			status, err := scalarString(ctx, q, "SELECT status FROM turns WHERE id = ?", turn)
			if err != nil {
				return err
			}
			outcome := "failed"
			if status != nil && *status == "completed" {
				outcome = "completed"
			}
			if _, err := q.ExecContext(ctx, "UPDATE api_bot_join_receipts SET state = 'applied', outcome = ?, processed_at = ? WHERE session_id = ? AND turn_id = ? AND state = 'pending'", outcome, now, sess.id, turn); err != nil {
				return err
			}
		}
		newVal, err := settledCheckpoint(val)
		if err != nil {
			return errSkip
		}
		cp, err := db.NewCheckpoint(newVal)
		if err != nil {
			return errSkip
		}
		encoded, err := serdejson.MarshalSortedString(cp.Value())
		if err != nil {
			return err
		}
		n, err := execRows(ctx, q, "UPDATE api_bot_sessions SET checkpoint_json = ?, revision = ?, updated_at = ? WHERE id = ? AND revision = ?", encoded, sess.revision+1, now, sess.id, sess.revision)
		if err != nil {
			return err
		}
		if n != 1 {
			return errSkip
		}
		wrote = true
		return nil
	})
	if err != nil && !errors.Is(err, errSkip) {
		return err
	}
	if wrote {
		slog.Warn("API bot sweeper cleared abandoned pending checkpoint", "bot_id", sess.botID, "session_id", sess.id)
		s.Env.RemoveSessionCursor(sess.botID, sess.id)
		report.AbandonedCheckpoints++
	}
	return nil
}

func settledCheckpoint(val map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(val))
	for k, v := range val {
		out[k] = v
	}
	out["api_pending"] = false
	if p, _ := out["provider"].(string); p == openai.ID {
		state, err := DecodeState(out)
		if err != nil {
			return nil, err
		}
		state.ToolPending = nil
		openai.OpenAiCodec{}.SettleUnpairedToolCalls(&state, "not executed: turn ended")
		return EncodeState(&state)
	}
	pendingID, ok := out["tool_pending"].(string)
	if !ok {
		return out, nil
	}
	out["tool_pending"] = nil
	completed := []any{}
	if arr, ok := out["completed_tool_ids"].([]any); ok {
		for _, v := range arr {
			if s, ok := v.(string); ok {
				completed = append(completed, s)
			}
		}
	}
	has := false
	for _, v := range completed {
		if v == pendingID {
			has = true
		}
	}
	if !has {
		completed = append(completed, pendingID)
	}
	out["completed_tool_ids"] = completed
	messages, _ := out["messages"].([]any)
	messages = append([]any(nil), messages...)
	returned := false
	for _, m := range messages {
		obj, ok := m.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := obj["content"].([]any)
		if !ok {
			continue
		}
		for _, b := range blocks {
			if bo, ok := b.(map[string]any); ok && bo["tool_use_id"] == pendingID {
				returned = true
			}
		}
	}
	if !returned {
		messages = append(messages, map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type": "tool_result", "tool_use_id": pendingID, "content": "not executed: turn ended", "is_error": true,
			}},
		})
		out["messages"] = messages
	}
	return out, nil
}

func collect(ctx context.Context, q db.CoreConn, query string, args []any, fn func(scan func(...any) error) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

func execRows(ctx context.Context, q db.CoreConn, query string, args ...any) (int64, error) {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func assistantTranscriptExists(ctx context.Context, q db.CoreConn, turn string) (bool, error) {
	return scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'assistant' AND source = 'transcript')", turn)
}

func (s *Sweeper) sweepReservedAttemptsExceedingHardDeadline(ctx context.Context, report *SweepReport) error {
	timeout := s.Env.TurnTimeoutSecs(ctx)
	cutoff := db.IsoIn(-int64(timeout + 120))
	type stale struct {
		id                 string
		bot, session, turn *string
		createdAt          string
	}
	var attempts []stale
	err := s.Store.Read(func(q db.CoreConn) error {
		return collect(ctx, q, "SELECT id, bot_id, session_id, turn_id, created_at FROM api_bot_attempts WHERE state = 'reserved' AND created_at < ?", []any{cutoff}, func(scan func(...any) error) error {
			var a stale
			if err := scan(&a.id, &a.bot, &a.session, &a.turn, &a.createdAt); err != nil {
				return err
			}
			attempts = append(attempts, a)
			return nil
		})
	})
	if err != nil {
		return err
	}
	for _, a := range attempts {
		var settledState string
		var clearedSession, clearedBot *string
		changed := false
		err := s.Store.Write(ctx, func(q db.CoreConn) error {
			changed, clearedSession, clearedBot = false, nil, nil
			hasResponse := false
			if a.turn != nil {
				hasResponse, _ = assistantTranscriptExists(ctx, q, *a.turn)
			}
			settledState = "unknown"
			if hasResponse {
				settledState = "recorded"
			}
			now := db.Now()
			n, err := execRows(ctx, q, "UPDATE api_bot_attempts SET state = ?, finished_at = COALESCE(finished_at, ?) WHERE id = ? AND state = 'reserved'", settledState, now, a.id)
			if err != nil {
				return err
			}
			if n != 1 {
				return errSkip
			}
			changed = true
			if a.session != nil {
				cleared, err := s.clearReservedSession(ctx, q, timeout, a.id, a.bot, *a.session, a.createdAt, now)
				if err != nil {
					return err
				}
				if cleared {
					clearedSession, clearedBot = a.session, a.bot
				}
			}
			return nil
		})
		if err != nil && !errors.Is(err, errSkip) {
			return err
		}
		if clearedSession != nil && clearedBot != nil {
			s.Env.RemoveSessionCursor(*clearedBot, *clearedSession)
		}
		if changed && err == nil {
			slog.Warn("API bot sweeper settled reserved attempt exceeding hard deadline", "attempt_id", a.id, "state", settledState)
			report.ReservedTimeouts++
		}
	}
	return nil
}

func (s *Sweeper) clearReservedSession(ctx context.Context, q db.CoreConn, timeout uint64, attemptID string, bot *string, sessionID, attemptCreatedAt, now string) (bool, error) {
	var rev, generation int64
	var raw, updatedAt string
	var found bool
	err := collect(ctx, q, "SELECT revision, generation, checkpoint_json, updated_at FROM api_bot_sessions WHERE id = ? AND retired_at IS NULL", []any{sessionID}, func(scan func(...any) error) error {
		found = true
		return scan(&rev, &generation, &raw, &updatedAt)
	})
	if err != nil || !found {
		return false, err
	}
	busy, err := s.sessionBusy(ctx, q, timeout, sessionID, bot, &attemptID, attemptCreatedAt, updatedAt)
	if err != nil || busy {
		return false, err
	}
	val, ok := decodeObject(raw)
	if !ok || val["api_pending"] != true {
		return false, nil
	}
	val["api_pending"] = false
	cp, err := db.NewCheckpoint(val)
	if err != nil {
		return false, nil
	}
	encoded, err := serdejson.MarshalSortedString(cp.Value())
	if err != nil {
		return false, err
	}
	n, err := execRows(ctx, q, "UPDATE api_bot_sessions SET checkpoint_json = ?, revision = ?, updated_at = ? WHERE id = ? AND revision = ? AND generation = ? AND updated_at = ?",
		encoded, rev+1, now, sessionID, rev, generation, updatedAt)
	if err != nil {
		return false, err
	}
	return n == 1 && bot != nil, nil
}

func (s *Sweeper) sweepStaleUnknownAttempts(ctx context.Context, report *SweepReport) error {
	timeout := s.Env.TurnTimeoutSecs(ctx)
	cutoff := db.IsoIn(-UnknownStaleSecs)
	type stale struct {
		attemptID, sessionID                         string
		bot                                          *string
		revision, generation                         int64
		checkpoint, sessionUpdatedAt, attemptCreated string
	}
	var items []stale
	err := s.Store.Read(func(q db.CoreConn) error {
		return collect(ctx, q,
			"SELECT DISTINCT a.id, s.id, s.bot_id, s.revision, s.generation, s.checkpoint_json, s.updated_at, a.created_at FROM api_bot_attempts a JOIN api_bot_sessions s ON s.id = a.session_id WHERE a.state = 'unknown' AND COALESCE(a.finished_at, a.created_at) < ? AND s.retired_at IS NULL",
			[]any{cutoff}, func(scan func(...any) error) error {
				var it stale
				if err := scan(&it.attemptID, &it.sessionID, &it.bot, &it.revision, &it.generation, &it.checkpoint, &it.sessionUpdatedAt, &it.attemptCreated); err != nil {
					return err
				}
				items = append(items, it)
				return nil
			})
	})
	if err != nil {
		return err
	}
	for _, it := range items {
		var busy bool
		err := s.Store.Read(func(q db.CoreConn) error {
			var err error
			busy, err = s.sessionBusy(ctx, q, timeout, it.sessionID, it.bot, &it.attemptID, it.attemptCreated, it.sessionUpdatedAt)
			return err
		})
		if err != nil {
			return err
		}
		if busy {
			continue
		}
		val, ok := decodeObject(it.checkpoint)
		if !ok || val["api_pending"] != true {
			continue
		}
		val["api_pending"] = false
		cp, err := db.NewCheckpoint(val)
		if err != nil {
			continue
		}
		encoded, err := serdejson.MarshalSortedString(cp.Value())
		if err != nil {
			return err
		}
		changed := false
		err = s.Store.Write(ctx, func(q db.CoreConn) error {
			n, err := execRows(ctx, q, "UPDATE api_bot_sessions SET checkpoint_json = ?, revision = ?, updated_at = ? WHERE id = ? AND revision = ? AND generation = ? AND updated_at = ? AND retired_at IS NULL",
				encoded, it.revision+1, db.Now(), it.sessionID, it.revision, it.generation, it.sessionUpdatedAt)
			changed = n == 1
			return err
		})
		if err != nil {
			return err
		}
		if changed {
			slog.Warn("API bot sweeper cleared api_pending for stale unknown attempt", "attempt_id", it.attemptID, "session_id", it.sessionID)
			if it.bot != nil {
				s.Env.RemoveSessionCursor(*it.bot, it.sessionID)
			}
			report.StaleUnknowns++
		}
	}
	return nil
}

func (s *Sweeper) sessionBusy(ctx context.Context, q db.CoreConn, timeout uint64, sessionID string, bot, unknownAttempt *string, unknownCreatedAt, sessionUpdatedAt string) (bool, error) {
	if bot != nil && s.Env.HasLiveTurn(*bot) {
		return true, nil
	}
	if cmpTS(sessionUpdatedAt, db.IsoIn(-UnknownStaleSecs)) >= 0 {
		return true, nil
	}
	hard := int64(timeout) + 120
	fresh, err := scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE session_id = ? AND state = 'reserved' AND created_at >= ?)", sessionID, db.IsoIn(-hard))
	if err != nil || fresh {
		return fresh, err
	}
	exclude := ""
	if unknownAttempt != nil {
		exclude = *unknownAttempt
	}
	return scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE session_id = ? AND id != ? AND created_at > ?)", sessionID, exclude, unknownCreatedAt)
}

func (s *Sweeper) DetectStuck(ctx context.Context, botID string) *StuckInfo {
	if !s.Env.StartupGateReady() {
		return &StuckInfo{Reason: "startup_gate_quarantined", Message: "API 啟動閘已隔離"}
	}
	if s.Env.ExplicitRetireQuarantined(botID) {
		return &StuckInfo{Reason: "bot_quarantined", Message: "Bot 已被安全隔離"}
	}
	hard := int64(s.Env.TurnTimeoutSecs(ctx)) + 120
	var stalled bool
	_ = s.Store.Read(func(q db.CoreConn) error {
		var err error
		stalled, err = scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id = ? AND state = 'reserved' AND created_at < ?)", botID, db.IsoIn(-hard))
		if err != nil {
			stalled = false
		}
		return nil
	})
	if stalled {
		return &StuckInfo{Reason: "reserved_attempt_timeout", Message: "請求預留逾時未有結果"}
	}
	cutoff5m := db.IsoIn(-UnknownStaleSecs)
	var raw, updatedAt string
	var ownerTurn *string
	var found bool
	_ = s.Store.Read(func(q db.CoreConn) error {
		err := collect(ctx, q, "SELECT s.checkpoint_json, s.owner_turn_id, s.updated_at FROM api_bot_sessions s WHERE s.bot_id = ? AND s.retired_at IS NULL ORDER BY s.updated_at DESC LIMIT 1", []any{botID}, func(scan func(...any) error) error {
			found = true
			return scan(&raw, &ownerTurn, &updatedAt)
		})
		if err != nil {
			found = false
		}
		return nil
	})
	if !found {
		return nil
	}
	val, ok := decodeObject(raw)
	if !ok {
		return nil
	}
	apiPending, toolPending := pendingFlags(val)
	if !apiPending && !toolPending {
		return nil
	}
	ownerEnded := true
	if ownerTurn != nil {
		var status *string
		_ = s.Store.Read(func(q db.CoreConn) error {
			var err error
			status, err = scalarString(ctx, q, "SELECT status FROM turns WHERE id = ?", *ownerTurn)
			if err != nil {
				status = nil
			}
			return nil
		})
		ownerEnded = status == nil || (*status != "queued" && *status != "in_flight")
	}
	if ownerEnded {
		return &StuckInfo{Reason: "checkpoint_pending_after_owner_exit", Message: "回合結束但仍有未結算標記"}
	}
	var staleUnknown bool
	_ = s.Store.Read(func(q db.CoreConn) error {
		var err error
		staleUnknown, err = scalarBool(ctx, q, "SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id = ? AND state = 'unknown' AND COALESCE(finished_at, created_at) < ?)", botID, cutoff5m)
		if err != nil {
			staleUnknown = false
		}
		return nil
	})
	moving := s.Env.HasLiveTurn(botID) || cmpTS(updatedAt, cutoff5m) >= 0
	if staleUnknown && !moving {
		return &StuckInfo{Reason: "unknown_attempt_stuck", Message: "未知結果請求卡住未結清"}
	}
	return nil
}

func (s *Sweeper) StuckAPIBots(ctx context.Context) []StuckBotEntry {
	type bot struct{ id, name string }
	var bots []bot
	_ = s.Store.Read(func(q db.CoreConn) error {
		err := collect(ctx, q, "SELECT id, name FROM bots WHERE kind IN "+kinds.APISQLList+" AND deleted_at IS NULL", nil, func(scan func(...any) error) error {
			var b bot
			if err := scan(&b.id, &b.name); err != nil {
				return err
			}
			bots = append(bots, b)
			return nil
		})
		if err != nil {
			bots = nil
		}
		return nil
	})
	list := []StuckBotEntry{}
	for _, b := range bots {
		if stuck := s.DetectStuck(ctx, b.id); stuck != nil {
			list = append(list, StuckBotEntry{BotID: b.id, Name: b.name, Reason: stuck.Reason, Message: stuck.Message})
		}
	}
	return list
}
