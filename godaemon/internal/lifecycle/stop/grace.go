package stop

import (
	"context"
	"log/slog"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	InterruptGraceSecs = 60
	InterruptGraceEnv  = "AM_INTERRUPT_FLUSH_GRACE_SECS"
	InterruptHoldMax   = 30 * time.Minute
	EchoCaptureSlack   = 3 * time.Second
	logTailBytes       = 1024 * 1024
)

func parseGraceSecs(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n <= 0 {
		return InterruptGraceSecs
	}
	return n
}

func interruptGrace() time.Duration {
	secs := min(parseGraceSecs(os.Getenv(InterruptGraceEnv)), int64(math.MaxInt64/time.Second))
	return time.Duration(secs) * time.Second
}

type InterruptedTurn struct {
	RunID     ports.RunID
	TurnID    ports.TurnID
	SessionID string
	PromptID  string
	At        time.Time
}

type promptOfTurn struct {
	runID    ports.RunID
	turnID   ports.TurnID
	promptID string
}

func (s *Service) noteUserInterrupt(bot ports.BotID) {
	s.d.Runtime.CancelAPIErrorNudge(bot)
	s.noteUserInterruptAt(bot, s.d.Clock.Now())
}

func (s *Service) noteUserInterruptAt(bot ports.BotID, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds[bot] = at
}

func (s *Service) HoldOf(bot ports.BotID) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.holds[bot]
	return at, ok
}

func (s *Service) clearHold(bot ports.BotID, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.holds[bot]; ok && !x.After(at) {
		delete(s.holds, bot)
	}
}

func (s *Service) RememberPrompt(bot ports.BotID, run ports.RunID, turn ports.TurnID, promptID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.prompts[bot]; ok && p.runID == run && p.turnID == turn {
		return
	}
	s.prompts[bot] = promptOfTurn{runID: run, turnID: turn, promptID: promptID}
}

func (s *Service) PromptOfTurn(bot ports.BotID, run ports.RunID, turn ports.TurnID) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.prompts[bot]
	if !ok || p.runID != run || p.turnID != turn {
		return "", false
	}
	return p.promptID, true
}

func (s *Service) RetainBots(live []ports.BotID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gone := func(id ports.BotID) bool { return !slices.Contains(live, id) }
	for id := range s.ledger {
		if gone(id) {
			delete(s.ledger, id)
		}
	}
	for id := range s.holds {
		if gone(id) {
			delete(s.holds, id)
		}
	}
	for id := range s.echoes {
		if gone(id) {
			delete(s.echoes, id)
		}
	}
	for id := range s.prompts {
		if gone(id) {
			delete(s.prompts, id)
		}
	}
}

func (s *Service) expectInterruptEcho(bot ports.BotID, t InterruptedTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.echoes[bot] = t
}

func (s *Service) pendingEcho(bot ports.BotID) (InterruptedTurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.echoes[bot]
	return t, ok
}

func (s *Service) forgetEcho(bot ports.BotID, t InterruptedTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.echoes[bot] == t {
		delete(s.echoes, bot)
	}
}

func (s *Service) alreadyNoted(bot ports.BotID, turn ports.TurnID) bool {
	t, ok := s.pendingEcho(bot)
	return ok && t.TurnID == turn
}

func (s *Service) TerminalInterruptedLocked(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn, fromUser bool) error {
	if fromUser && !s.alreadyNoted(bot.ID, turn.ID) {
		s.NoteUserInterruptOf(ctx, bot, run, &turn)
	}
	return s.CloseTurn(ctx, bot.ID, run.ID, turn.ID, InterruptNote)
}

func (s *Service) NoteUserInterruptOf(ctx context.Context, bot db.Bot, run db.Run, inFlight *db.Turn) {
	s.noteUserInterrupt(bot.ID)
	t := InterruptedTurn{RunID: run.ID, PromptID: s.claudePromptID(ctx, bot, run), At: s.d.Clock.Now()}
	if inFlight != nil {
		t.TurnID = inFlight.ID
	}
	if trimmed(run.NativeSessionID) != "" {
		t.SessionID = *run.NativeSessionID
	}
	s.expectInterruptEcho(bot.ID, t)
}

type FailureEvidence struct {
	SessionID string
	PromptID  string
	StampedAt *time.Time
}

type Verdict int

const (
	Echo Verdict = iota
	NotEcho
	Superseded
)

type InFlight struct {
	TurnID ports.TurnID
	Began  *time.Time
}

func EchoVerdict(p InterruptedTurn, run ports.RunID, ev FailureEvidence, inFlight *InFlight) (Verdict, string) {
	given := strings.TrimSpace
	if p.RunID != run {
		return Superseded, ""
	}
	if a, b := given(p.SessionID), given(ev.SessionID); a != "" && b != "" && a != b {
		return NotEcho, "session 不是被中斷的那一段"
	}
	if a, b := given(p.PromptID), given(ev.PromptID); a != "" && b != "" {
		if a == b {
			return Echo, "同一則 prompt"
		}
		return NotEcho, "prompt id 不是被中斷的那一則"
	}
	if inFlight != nil && p.TurnID != "" && inFlight.TurnID == p.TurnID {
		return Echo, "在飛的就是被中斷的那一筆"
	}
	if ev.StampedAt == nil {
		return NotEcho, "證不出是被中斷的那一回合"
	}
	if ev.StampedAt.After(p.At.Add(EchoCaptureSlack)) {
		return NotEcho, "在 Esc 之後才擷取"
	}
	if inFlight != nil && inFlight.Began != nil && inFlight.Began.After(p.At) && ev.StampedAt.Add(time.Second).After(*inFlight.Began) {
		return NotEcho, "在新回合開始之後才擷取"
	}
	return Echo, "在 Esc 當下擷取"
}

func (s *Service) SettleInterruptEchoLocked(ctx context.Context, bot ports.BotID, run ports.RunID, ev FailureEvidence, inFlight *db.Turn) (bool, error) {
	p, ok := s.pendingEcho(bot)
	if !ok {
		return false, nil
	}
	var current *InFlight
	if inFlight != nil {
		current = &InFlight{TurnID: inFlight.ID}
		if began, ok := rstime.ParseRFC3339(inFlight.CreatedAt); ok {
			current.Began = &began.Instant
		}
	}
	verdict, why := EchoVerdict(p, run, ev, current)
	slog.Info("StopFailure 對上 Esc 標記", "bot", bot, "verdict", verdict, "why", why, "interrupted", p.TurnID)
	switch verdict {
	case Echo:
		if err := s.SettleLocked(ctx, bot, EvidenceEcho); err != nil {
			return false, err
		}
		s.forgetEcho(bot, p)
		return true, nil
	case Superseded:
		s.forgetEcho(bot, p)
	case NotEcho:
	}
	return false, nil
}

func jsonLine(line string) (map[string]any, bool) {
	v, err := serdejson.DecodeAny(line)
	if err != nil {
		return nil, false
	}
	m, _ := v.(map[string]any)
	return m, true
}

func logLines(log string) []string {
	lines := strings.Split(log, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

func field(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func text(v any, path ...string) string {
	s, _ := field(v, path...).(string)
	return s
}

func claudeLastPromptID(log string) string {
	lines := logLines(log)
	for i := len(lines) - 1; i >= 0; i-- {
		v, ok := jsonLine(lines[i])
		if !ok || field(v, "isSidechain") == true {
			continue
		}
		if p := strings.TrimSpace(text(v, "promptId")); p != "" {
			return p
		}
	}
	return ""
}

func (s *Service) claudePromptID(ctx context.Context, bot db.Bot, run db.Run) string {
	if bot.Kind != "claude" {
		return ""
	}
	if host, err := s.botHost(ctx, bot.ID); err != nil || host != localHost {
		return ""
	}
	log, ok := s.claudeLog(ctx, bot, run)
	if !ok {
		return ""
	}
	return claudeLastPromptID(log)
}

func GraceRemaining(interruptedAt time.Time, userInputSince bool, idle time.Duration, now time.Time, grace time.Duration) (time.Duration, bool) {
	since := max(now.Sub(interruptedAt), 0)
	if since >= InterruptHoldMax || userInputSince {
		return 0, false
	}
	left := grace - min(idle, since)
	return left, left > 0
}

func lineTime(v map[string]any) (time.Time, bool) {
	t, ok := rstime.ParseRFC3339(text(v, "timestamp"))
	return t.Instant, ok
}

func claudeUserText(line string) (string, bool) {
	v, ok := jsonLine(line)
	if !ok || text(v, "type") != "user" {
		return "", false
	}
	for _, flag := range []string{"isMeta", "isSidechain", "isCompactSummary", "isVisibleInTranscriptOnly"} {
		if v[flag] == true {
			return "", false
		}
	}
	var raw string
	switch content := field(v, "message", "content").(type) {
	case string:
		raw = content
	case []any:
		var parts []string
		for _, p := range content {
			if text(p, "type") != "text" {
				return "", false
			}
			if t, ok := field(p, "text").(string); ok {
				parts = append(parts, t)
			}
		}
		raw = strings.Join(parts, "\n")
	default:
		return "", false
	}
	head := strings.TrimLeftFunc(raw, unicode.IsSpace)
	for _, echo := range []string{"<command-name>", "<command-message>", "<command-args>", "<local-command-", "<system-reminder>", "<task-notification>", "Caveat: The messages below"} {
		if strings.HasPrefix(head, echo) {
			return "", false
		}
	}
	return raw, true
}

func codexUserText(line string) (string, bool) {
	v, ok := jsonLine(line)
	if !ok || text(v, "type") != "response_item" || text(v, "payload", "type") != "message" || text(v, "payload", "role") != "user" {
		return "", false
	}
	content, _ := field(v, "payload", "content").([]any)
	if len(content) == 0 {
		return "", false
	}
	var parts []string
	for _, p := range content {
		if text(p, "type") != "input_text" {
			return "", false
		}
		if t, ok := field(p, "text").(string); ok {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n"), true
}

func claudeInterruptMarker(v map[string]any) bool {
	if _, ok := v["interruptedMessageId"]; ok {
		return true
	}
	parts, _ := field(v, "message", "content").([]any)
	return slices.ContainsFunc(parts, func(p any) bool { return strings.HasPrefix(text(p, "text"), "[Request interrupted by user") })
}

func endedTurn(v map[string]any) bool {
	return text(v, "type") == "assistant" && text(v, "message", "stop_reason") == "end_turn"
}

func claudeInterruptedAt(log string) (time.Time, bool) {
	var last time.Time
	found := false
	for _, line := range logLines(log) {
		v, ok := jsonLine(line)
		if !ok {
			continue
		}
		switch {
		case text(v, "type") == "user" && claudeInterruptMarker(v):
			last, found = lineTime(v)
		case text(v, "type") == "user":
			if _, typed := claudeUserText(line); typed {
				found = false
			}
		case endedTurn(v):
			found = false
		}
	}
	return last, found
}

func codexAborted(v map[string]any) bool {
	return text(v, "type") == "event_msg" && text(v, "payload", "type") == "turn_aborted" && text(v, "payload", "reason") == "interrupted"
}

func codexCompleted(v map[string]any) bool {
	return text(v, "type") == "event_msg" && text(v, "payload", "type") == "task_complete"
}

func isChildNotice(t string) bool {
	return strings.HasPrefix(strings.TrimLeftFunc(t, unicode.IsSpace), "<subagent_notification>")
}

func codexInterruptedAt(log string) (time.Time, bool) {
	var last time.Time
	found := false
	for _, line := range logLines(log) {
		if t, ok := codexUserText(line); ok {
			if !isChildNotice(t) {
				found = false
			}
			continue
		}
		v, ok := jsonLine(line)
		if !ok {
			continue
		}
		switch {
		case codexCompleted(v):
			found = false
		case codexAborted(v):
			last, found = lineTime(v)
		}
	}
	return last, found
}

func anyLine(log string, pred func(v map[string]any, line string) bool) bool {
	return slices.ContainsFunc(logLines(log), func(line string) bool {
		v, ok := jsonLine(line)
		return ok && pred(v, line)
	})
}

func notBefore(v map[string]any, since time.Time) bool {
	t, ok := lineTime(v)
	return ok && !t.Before(since)
}

func claudeInterruptedSince(log string, since time.Time) bool {
	return anyLine(log, func(v map[string]any, _ string) bool {
		return text(v, "type") == "user" && v["isSidechain"] != true && claudeInterruptMarker(v) && notBefore(v, since)
	})
}

func codexInterruptedSince(log string, since time.Time) bool {
	return anyLine(log, func(v map[string]any, _ string) bool { return codexAborted(v) && notBefore(v, since) })
}

func lastIndex(lines []string, pred func(string) bool) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if pred(lines[i]) {
			return i
		}
	}
	return -1
}

func claudeInterruptedAfter(log string, sent []string) bool {
	lines := logLines(log)
	start := lastIndex(lines, func(l string) bool {
		t, ok := claudeUserText(l)
		return ok && slices.ContainsFunc(sent, func(s string) bool { return pastedcontent.IsSent(t, s) })
	})
	if start < 0 {
		return false
	}
	for _, line := range lines[start+1:] {
		v, ok := jsonLine(line)
		if !ok || v["isSidechain"] == true {
			continue
		}
		if text(v, "type") == "user" && claudeInterruptMarker(v) {
			return true
		}
		if endedTurn(v) {
			return false
		}
	}
	return false
}

func codexInterruptedAfter(log string, sent []string) bool {
	lines := logLines(log)
	start := lastIndex(lines, func(l string) bool {
		t, ok := codexUserText(l)
		return ok && slices.Contains(sent, t)
	})
	if start < 0 {
		return false
	}
	for _, line := range lines[start+1:] {
		v, ok := jsonLine(line)
		if !ok {
			continue
		}
		if codexAborted(v) {
			return true
		}
		if codexCompleted(v) {
			return false
		}
	}
	return false
}

func (s *Service) readTail(ctx context.Context, path string) (string, bool) {
	f, err := s.d.FS.OpenRegular(ctx, path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat(ctx)
	if err != nil {
		return "", false
	}
	buf, err := f.ReadAt(ctx, max(st.Len-logTailBytes, 0), logTailBytes)
	if err != nil {
		return "", false
	}
	return strings.ToValidUTF8(string(buf), "�"), true
}

func (s *Service) claudeLog(ctx context.Context, bot db.Bot, run db.Run) (string, bool) {
	path := str(run.TranscriptPath)
	if strings.TrimSpace(path) == "" || !s.d.Turns.LocalTranscriptAllowed(ctx, bot, path) {
		return "", false
	}
	return s.readTail(ctx, path)
}

func (s *Service) sessionLog(ctx context.Context, bot db.Bot, run db.Run) (string, bool) {
	if host, err := s.botHost(ctx, bot.ID); err != nil || host != localHost {
		return "", false
	}
	switch bot.Kind {
	case "claude":
		return s.claudeLog(ctx, bot, run)
	case "codex":
		if trimmed(run.NativeSessionID) == "" {
			return "", false
		}
		path, ok, err := s.d.Transcripts.LocalCodexRolloutPath(ctx, bot.ID, *run.NativeSessionID)
		if err != nil || !ok {
			return "", false
		}
		return s.readTail(ctx, path)
	}
	return "", false
}

func (s *Service) logInterruptedAt(ctx context.Context, bot db.Bot, run db.Run) (time.Time, bool) {
	log, ok := s.sessionLog(ctx, bot, run)
	if !ok {
		return time.Time{}, false
	}
	if bot.Kind == "claude" {
		return claudeInterruptedAt(log)
	}
	return codexInterruptedAt(log)
}

func (s *Service) logInterruptedAfter(ctx context.Context, bot db.Bot, run db.Run, sent []string) bool {
	if bot.Kind == "codex" && s.d.Turns.CodexInterruptedAfter(ctx, bot, run, sent) {
		return true
	}
	log, ok := s.sessionLog(ctx, bot, run)
	if !ok {
		return false
	}
	if bot.Kind == "claude" {
		return claudeInterruptedAfter(log, sent)
	}
	return codexInterruptedAfter(log, sent)
}

func (s *Service) logShowsPromptSince(ctx context.Context, bot db.Bot, run db.Run, prompt string, since time.Time) bool {
	log, ok := s.sessionLog(ctx, bot, run)
	if !ok {
		return false
	}
	return anyLine(log, func(v map[string]any, line string) bool {
		if !notBefore(v, since) {
			return false
		}
		if bot.Kind == "claude" {
			t, ok := claudeUserText(line)
			return ok && pastedcontent.IsSent(t, prompt)
		}
		t, ok := codexUserText(line)
		return ok && t == prompt
	})
}

func (s *Service) logInterruptedSince(ctx context.Context, bot db.Bot, run db.Run, since time.Time) bool {
	log, ok := s.sessionLog(ctx, bot, run)
	if !ok {
		return false
	}
	if bot.Kind == "claude" {
		return claudeInterruptedSince(log, since)
	}
	return codexInterruptedSince(log, since)
}

func (s *Service) Hold(ctx context.Context, bot db.Bot, run db.Run, conversation string) (time.Duration, bool) {
	noted, hasNoted := s.HoldOf(bot.ID)
	at, logged := s.logInterruptedAt(ctx, bot, run)
	switch {
	case hasNoted && (!logged || noted.After(at)):
		at = noted
	case !logged:
		return 0, false
	}
	var newer bool
	if _, err := s.queryRow(ctx, "SELECT EXISTS(SELECT 1 FROM turns WHERE conversation_id = ? AND status <> 'queued' AND created_at > ?)",
		[]any{conversation, rstime.Time{Instant: at}.ISOMillis()}, &newer); err != nil {
		newer = false
	}
	s.d.Turns.ObserveIdle(run.ID, run.AgentStatus)
	idle, _ := s.d.Turns.IdleFor(run.ID)
	left, wait := GraceRemaining(at, newer, idle, s.d.Clock.Now(), interruptGrace())
	if !wait {
		if hasNoted {
			s.clearHold(bot.ID, noted)
		}
		return 0, false
	}
	return left, true
}
