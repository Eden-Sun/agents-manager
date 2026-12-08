package lcaux

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	BackgroundStuckAfterSecs int64 = 3600
	backgroundBottomLines          = 8
	claudeShellMark                = "/.claude/shell-snapshots/snapshot-"
	psArgsCmd                      = "ps -Awwo pid=,ppid=,args= 2>/dev/null"
	listenMark                     = "---AM-LISTEN---"
)

type BackgroundEntry struct {
	N        uint32
	Since    *int64
	Stuck    bool
	Notified bool
}

type StuckJob struct {
	RunID string
	Since int64
	Count uint32
}

type BackgroundDuration struct {
	Since int64
	Secs  int64
	Stuck bool
}

type JobCounts interface {
	BackgroundJobs() *BackgroundCounts
}

type BackgroundCounts struct {
	mu      sync.Mutex
	clock   ports.Clock
	entries map[string]BackgroundEntry
}

func NewBackgroundCounts(clock ports.Clock) *BackgroundCounts {
	return &BackgroundCounts{
		clock:   clock,
		entries: map[string]BackgroundEntry{},
	}
}

func (c *BackgroundCounts) BackgroundJobs() *BackgroundCounts {
	return c
}

func (c *BackgroundCounts) nowMS() int64 {
	if c.clock != nil {
		return c.clock.NowUnixMS()
	}
	return time.Now().UnixMilli()
}

func backgroundStuckAt(since *int64, nowMS int64) bool {
	return since != nil && nowMS-*since >= BackgroundStuckAfterSecs*1000
}

func (c *BackgroundCounts) Record(runID string, n uint32) bool {
	return c.RecordAt(runID, n, c.nowMS())
}

func (c *BackgroundCounts) RecordAt(runID string, n uint32, nowMS int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, existed := c.entries[runID]
	var since *int64
	if n > 0 {
		if existed && prev.Since != nil {
			v := *prev.Since
			since = &v
		} else {
			v := nowMS
			since = &v
		}
	}
	stuck := backgroundStuckAt(since, nowMS)
	notified := existed && sameInt64Ptr(prev.Since, since) && prev.Notified
	c.entries[runID] = BackgroundEntry{
		N:        n,
		Since:    since,
		Stuck:    stuck,
		Notified: notified,
	}
	return !existed || prev.N != n || prev.Stuck != stuck
}

func sameInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (c *BackgroundCounts) Entry(runID string) (BackgroundEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[runID]
	if !ok {
		return BackgroundEntry{}, false
	}
	if e.Since != nil {
		v := *e.Since
		e.Since = &v
	}
	return e, true
}

func (c *BackgroundCounts) TakeNewlyStuck(nowMS int64) []StuckJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []StuckJob
	for runID, e := range c.entries {
		if e.Since == nil || e.N == 0 || e.Notified || !backgroundStuckAt(e.Since, nowMS) {
			continue
		}
		e.Notified = true
		e.Stuck = true
		c.entries[runID] = e
		out = append(out, StuckJob{
			RunID: runID,
			Since: *e.Since,
			Count: e.N,
		})
	}
	return out
}

func (c *BackgroundCounts) TakeNewlyStuckNow() []StuckJob {
	return c.TakeNewlyStuck(c.nowMS())
}

func (c *BackgroundCounts) Known(runID string) (uint32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[runID]
	if !ok {
		return 0, false
	}
	return e.N, true
}

func (c *BackgroundCounts) Get(runID string) uint32 {
	n, _ := c.Known(runID)
	return n
}

func (c *BackgroundCounts) Duration(runID string) (BackgroundDuration, bool) {
	c.mu.Lock()
	e, ok := c.entries[runID]
	var since int64
	if ok && e.Since != nil {
		since = *e.Since
	} else {
		ok = false
	}
	c.mu.Unlock()
	if !ok {
		return BackgroundDuration{}, false
	}
	now := c.nowMS()
	diff := now - since
	if diff < 0 {
		diff = 0
	}
	return BackgroundDuration{
		Since: since,
		Secs:  diff / 1000,
		Stuck: backgroundStuckAt(&since, now),
	}, true
}

func (c *BackgroundCounts) RetainRuns(active []string, hooks ...func([]string)) {
	keep := make(map[string]struct{}, len(active))
	for _, id := range active {
		keep[id] = struct{}{}
	}
	c.mu.Lock()
	for id := range c.entries {
		if _, ok := keep[id]; !ok {
			delete(c.entries, id)
		}
	}
	c.mu.Unlock()
	for _, hook := range hooks {
		if hook != nil {
			hook(active)
		}
	}
}

func ParseBackgroundJobs(kind, screen string) uint32 {
	var nonEmpty []string
	for _, line := range splitRustLines(screen) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	start := 0
	if len(nonEmpty) > backgroundBottomLines {
		start = len(nonEmpty) - backgroundBottomLines
	}
	bottom := nonEmpty[start:]
	switch kind {
	case "claude":
		for i := len(bottom) - 1; i >= 0; i-- {
			if n, ok := claudeShells(bottom[i]); ok {
				return n
			}
		}
		return 0
	case "codex":
		for i := len(bottom) - 1; i >= 0; i-- {
			if n, ok := codexTerminals(bottom[i]); ok {
				return n
			}
		}
		return 0
	case "agy":
		for i := len(bottom) - 1; i >= 0; i-- {
			line := bottom[i]
			hasTasksSeg := false
			for _, seg := range strings.Split(line, "·") {
				if strings.TrimSpace(seg) == "/tasks" {
					hasTasksSeg = true
					break
				}
			}
			if !hasTasksSeg {
				continue
			}
			if n, ok := claudeShells(line); ok {
				return n
			}
		}
		return 0
	default:
		return 0
	}
}

func isClaudeTaskUnit(unit string) bool {
	switch unit {
	case "shell", "shells", "shell(s)",
		"monitor", "monitors", "monitor(s)",
		"task", "tasks", "task(s)",
		"background task", "background tasks", "background task(s)",
		"background agent", "background agents",
		"background dynamic workflow", "background dynamic workflows",
		"cloud session", "cloud sessions",
		"cloud dynamic workflow", "cloud dynamic workflows",
		"mcp task", "mcp tasks",
		"scheduled task", "scheduled tasks",
		"team", "teams",
		"artifact comment monitor", "artifact comment monitors":
		return true
	default:
		return false
	}
}

func claudeShells(line string) (uint32, bool) {
	for _, seg := range strings.Split(line, "·") {
		seg = strings.TrimSpace(seg)
		var sum uint32
		found := false
		okSeg := true
		for _, part := range strings.Split(seg, ",") {
			part = strings.TrimSpace(part)
			stripped := part
			if rest, ok := strings.CutPrefix(part, "◇"); ok {
				stripped = strings.TrimLeft(rest, " \t\n\r")
			}
			if stripped == "" || stripped[0] < '0' || stripped[0] > '9' {
				okSeg = false
				break
			}
			nStr, unit, ok := strings.Cut(stripped, " ")
			if !ok {
				okSeg = false
				break
			}
			n, err := strconv.ParseUint(nStr, 10, 32)
			if err != nil {
				okSeg = false
				break
			}
			unit = strings.ToLower(strings.TrimSpace(unit))
			if !isClaudeTaskUnit(unit) {
				okSeg = false
				break
			}
			sum += uint32(n)
			found = true
		}
		if okSeg && found {
			return sum, true
		}
	}
	return 0, false
}

func codexTerminals(line string) (uint32, bool) {
	for _, seg := range strings.Split(line, "·") {
		seg = strings.TrimSpace(seg)
		nStr, rest, ok := strings.Cut(seg, " ")
		if !ok {
			continue
		}
		if rest != "background terminal running" && rest != "background terminals running" {
			continue
		}
		n, err := strconv.ParseUint(nStr, 10, 32)
		if err != nil {
			continue
		}
		return uint32(n), true
	}
	return 0, false
}

func ServiceShells(ps string, listening map[int32]struct{}, paneShell int32) uint32 {
	children := map[int32][]int32{}
	toolShell := map[int32]struct{}{}
	for _, line := range splitRustLines(ps) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid64, err1 := strconv.ParseInt(fields[0], 10, 32)
		ppid64, err2 := strconv.ParseInt(fields[1], 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		pid := int32(pid64)
		ppid := int32(ppid64)
		children[ppid] = append(children[ppid], pid)
		if strings.Contains(line, claudeShellMark) {
			toolShell[pid] = struct{}{}
		}
	}
	subtreeHasListening := func(root int32) bool {
		queue := []int32{root}
		for i := 0; i < len(queue); i++ {
			cur := queue[i]
			if _, ok := listening[cur]; ok {
				return true
			}
			queue = append(queue, children[cur]...)
		}
		return false
	}
	var count uint32
	stack := []int32{paneShell}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range children[pid] {
			if _, isTool := toolShell[c]; isTool {
				if subtreeHasListening(c) {
					count++
				}
			} else {
				stack = append(stack, c)
			}
		}
	}
	return count
}

func ListeningPIDs(fpn string) map[int32]struct{} {
	out := map[int32]struct{}{}
	for _, line := range splitRustLines(fpn) {
		rest, ok := strings.CutPrefix(line, "p")
		if !ok {
			continue
		}
		pid64, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 32)
		if err != nil {
			continue
		}
		out[int32(pid64)] = struct{}{}
	}
	return out
}

type ServicesDeps struct {
	Store    *db.CoreStore
	Herdr    ports.HerdrPort
	HostRun  ports.HostRuntime
	HostExec ports.HostExecPort
}

func botHost(ctx context.Context, store *db.CoreStore, botID string) (string, bool) {
	var host string
	var found bool
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND p.handed_off_to IS NULL LIMIT 1`, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(&host)
	})
	if err != nil || !found {
		return "", false
	}
	return host, true
}

func Services(ctx context.Context, deps ServicesDeps, run db.Run, pane string) uint32 {
	if deps.Store == nil || deps.Herdr == nil || deps.HostRun == nil || deps.HostExec == nil {
		return 0
	}
	host, ok := botHost(ctx, deps.Store, run.BotID)
	if !ok {
		return 0
	}
	fence, err := deps.HostRun.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return 0
	}
	session, err := deps.HostRun.SessionForRun(ctx, run.ID)
	if err != nil || session == nil {
		return 0
	}
	shellInfo, err := deps.Herdr.PaneShell(ctx, *fence, *session, pane)
	if err != nil || shellInfo.ShellPID == nil {
		return 0
	}
	execCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	script := psArgsCmd + "; echo '" + listenMark + "'; lsof -nP -iTCP -sTCP:LISTEN -Fp 2>/dev/null; true"
	res, err := deps.HostExec.Exec(execCtx, *fence, script, nil)
	if err != nil {
		return 0
	}
	psOut, listenOut, ok := strings.Cut(string(res.Stdout), listenMark)
	if !ok {
		return 0
	}
	return ServiceShells(psOut, ListeningPIDs(listenOut), int32(*shellInfo.ShellPID))
}

func IdentityRecoveryReason(adopted int64, native, terminal *string) *string {
	hasIdentity := false
	for _, ptr := range []*string{native, terminal} {
		if ptr != nil && strings.TrimSpace(*ptr) != "" {
			hasIdentity = true
			break
		}
	}
	if adopted == 1 && !hasIdentity {
		reason := "missing_instance_identity"
		return &reason
	}
	return nil
}

type RunOverlayProvider interface {
	ComposerWarning(runID string) bool
	AgyWaiting(statusJSON *string, runID string, onScreen uint32) any
	HookDetails(runID string) (tasks any, crons any)
	BlockedReason(runID string) any
	PromptSuggestion(runID string, status *string) any
	CompactingSince(runID string, now time.Time) any
	TurnErrorKind(turnError string) *string
}

type RunWire struct {
	ID                    string  `json:"id"`
	BotID                 string  `json:"bot_id"`
	State                 string  `json:"state"`
	AgentStatus           string  `json:"agent_status"`
	WorkspaceID           *string `json:"workspace_id"`
	PaneID                *string `json:"pane_id"`
	TabID                 *string `json:"tab_id"`
	Adopted               int64   `json:"adopted"`
	AgentName             *string `json:"agent_name"`
	HerdrSession          *string `json:"herdr_session"`
	AgentTitle            *string `json:"agent_title"`
	StatusLine            *string `json:"status_line"`
	StatusJSON            *string `json:"status_json"`
	UpdateNotice          *string `json:"update_notice"`
	RuntimeModel          *string `json:"runtime_model"`
	RuntimeEffort         *string `json:"runtime_effort"`
	RuntimeFast           *int64  `json:"runtime_fast"`
	RuntimeIdentity       *string `json:"runtime_identity"`
	RuntimeRolePolicy     *string `json:"runtime_role_policy"`
	DaemonURLInjected     int64   `json:"daemon_url_injected"`
	TurnError             *string `json:"turn_error"`
	TerminalID            *string `json:"terminal_id"`
	NativeSessionID       *string `json:"native_session_id"`
	TranscriptPath        *string `json:"transcript_path"`
	LastReadRevision      *int64  `json:"last_read_revision"`
	LastReadTailHash      *string `json:"last_read_tail_hash"`
	StartedAt             string  `json:"started_at"`
	EndedAt               *string `json:"ended_at"`
	ResumeSessionID       *string `json:"resume_session_id"`
	ResumeOutcome         *string `json:"resume_outcome"`
	AgentStatusSince      *string `json:"agent_status_since"`
	SubagentJSON          *string `json:"subagent_json"`
	LaunchRev             *string `json:"launch_rev"`
	LiveRev               *string `json:"live_rev"`
	CodexInstantInterrupt *int64  `json:"codex_instant_interrupt"`
	AgySendNow            *int64  `json:"agy_send_now"`
	CliVersion            *string `json:"cli_version"`
}

func WireRun(r db.Run) RunWire {
	return RunWire{
		ID:                    r.ID,
		BotID:                 r.BotID,
		State:                 r.State,
		AgentStatus:           r.AgentStatus,
		WorkspaceID:           r.WorkspaceID,
		PaneID:                r.PaneID,
		TabID:                 r.TabID,
		Adopted:               r.Adopted,
		AgentName:             r.AgentName,
		HerdrSession:          r.HerdrSession,
		AgentTitle:            r.AgentTitle,
		StatusLine:            r.StatusLine,
		StatusJSON:            r.StatusJSON,
		UpdateNotice:          r.UpdateNotice,
		RuntimeModel:          r.RuntimeModel,
		RuntimeEffort:         r.RuntimeEffort,
		RuntimeFast:           r.RuntimeFast,
		RuntimeIdentity:       r.RuntimeIdentity,
		RuntimeRolePolicy:     r.RuntimeRolePolicy,
		DaemonURLInjected:     r.DaemonURLInjected,
		TurnError:             r.TurnError,
		TerminalID:            r.TerminalID,
		NativeSessionID:       r.NativeSessionID,
		TranscriptPath:        r.TranscriptPath,
		LastReadRevision:      r.LastReadRevision,
		LastReadTailHash:      r.LastReadTailHash,
		StartedAt:             r.StartedAt,
		EndedAt:               r.EndedAt,
		ResumeSessionID:       r.ResumeSessionID,
		ResumeOutcome:         r.ResumeOutcome,
		AgentStatusSince:      r.AgentStatusSince,
		SubagentJSON:          r.SubagentJSON,
		LaunchRev:             r.LaunchRev,
		LiveRev:               r.LiveRev,
		CodexInstantInterrupt: r.CodexInstantInterrupt,
		AgySendNow:            r.AgySendNow,
		CliVersion:            r.CliVersion,
	}
}

func RunJSON(counts *BackgroundCounts, clock ports.Clock, overlay RunOverlayProvider, run any, runID *string) (map[string]any, error) {
	if run == nil {
		return nil, nil
	}
	switch r := run.(type) {
	case db.Run:
		run = WireRun(r)
	case *db.Run:
		if r == nil {
			return nil, nil
		}
		run = WireRun(*r)
	}
	raw, err := serdejson.Marshal(run)
	if err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj == nil || runID == nil {
		return obj, nil
	}
	id := *runID
	var adopted int64
	if rawAdopted, ok := obj["adopted"]; ok {
		adopted = anyToInt64(rawAdopted)
	}
	native := anyToStringPtr(obj["native_session_id"])
	terminal := anyToStringPtr(obj["terminal_id"])
	obj["identity_recovery_reason"] = IdentityRecoveryReason(adopted, native, terminal)

	composerWarning := false
	if overlay != nil {
		composerWarning = overlay.ComposerWarning(id)
	}
	obj["composer_unreadable"] = composerWarning

	var knownPtr *uint32
	var onScreen uint32
	if counts != nil {
		if n, ok := counts.Known(id); ok {
			v := n
			knownPtr = &v
			onScreen = n
		}
	}
	obj["background_jobs"] = knownPtr

	var sinceStr *string
	var secsPtr *int64
	stuck := false
	if counts != nil {
		if d, ok := counts.Duration(id); ok {
			s := time.UnixMilli(d.Since).UTC().Format("2006-01-02T15:04:05.000Z")
			sinceStr = &s
			secs := d.Secs
			secsPtr = &secs
			stuck = d.Stuck
		}
	}
	obj["background_since"] = sinceStr
	obj["background_secs"] = secsPtr
	obj["background_stuck"] = stuck

	var agyWaiting any
	if overlay != nil {
		agyWaiting = overlay.AgyWaiting(anyToStringPtr(obj["status_json"]), id, onScreen)
	}
	obj["agy_waiting"] = agyWaiting

	var tasks, crons any
	if overlay != nil {
		tasks, crons = overlay.HookDetails(id)
	}
	if tasks == nil {
		obj["background_source"] = nil
	} else {
		obj["background_source"] = "hook"
	}
	obj["background_tasks"] = tasks
	obj["session_crons"] = crons

	status := anyToStringPtr(obj["agent_status"])
	if status != nil && *status == "blocked" && overlay != nil {
		obj["blocked_reason"] = overlay.BlockedReason(id)
	} else {
		obj["blocked_reason"] = nil
	}

	if overlay != nil {
		obj["prompt_suggestion"] = overlay.PromptSuggestion(id, status)
	} else {
		obj["prompt_suggestion"] = nil
	}

	now := time.Now().UTC()
	if clock != nil {
		now = clock.Now().UTC()
	}
	if overlay != nil {
		obj["compacting_since"] = overlay.CompactingSince(id, now)
	} else {
		obj["compacting_since"] = nil
	}

	var turnErrKind *string
	if te := anyToStringPtr(obj["turn_error"]); te != nil && strings.TrimSpace(*te) != "" && overlay != nil {
		turnErrKind = overlay.TurnErrorKind(*te)
	}
	obj["turn_error_kind"] = turnErrKind

	return obj, nil
}

func anyToStringPtr(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

func anyToInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case interface{ Int64() (int64, error) }:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}
