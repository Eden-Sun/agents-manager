package lcaux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	DefaultSessionName = "default"
	localHostName      = "local"
)

type ClaudeWorkingState int

const (
	ClaudeWorkingWorking ClaudeWorkingState = iota
	ClaudeWorkingIdle
	ClaudeWorkingUnknown
)

type DefaultSessionProjection interface {
	CreateImportedBot(ctx context.Context, projectID, botID, agentName, kind string, pickName func(used map[string]struct{}) string) (string, error)
}

type DefaultSessionHerdr interface {
	Ping(ctx context.Context) error
	AgentList(ctx context.Context) ([]herdr.AgentInfo, error)
	AgentGet(ctx context.Context, target string) (*herdr.AgentInfo, error)
}

type DefaultSessionHost interface {
	SetDefaultConnected(ctx context.Context, connected bool)
	WatchPaneOnSession(ctx context.Context, host, session, paneID string)
	UnwatchPaneOnSession(ctx context.Context, host, session, paneID string)
	ScheduleCodexNoticeCapture(botID, runID string)
	MarkRunExited(ctx context.Context, runID, reason string)
	ClaudeWorkingReport(ctx context.Context, run db.Run) ClaudeWorkingState
}

type DefaultSessionDeps struct {
	Isolated    bool
	DefaultSync *appstate.Mutex
	BotLock     ports.BotLock
	Store       *db.CoreStore
	Clock       ports.Clock
	Herdr       DefaultSessionHerdr
	Projection  DefaultSessionProjection
	Host        DefaultSessionHost
	Sink        ports.EventSink
}

func HerdrSessionID(agent herdr.AgentInfo) *string {
	if len(agent.AgentSession) == 0 {
		return nil
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(agent.AgentSession, &obj); err != nil || obj == nil {
		return nil
	}
	if kind, ok := obj["kind"].(string); ok && kind != "id" {
		return nil
	}
	val, ok := obj["value"].(string)
	if !ok {
		return nil
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func SessionAbsent(err error) bool {
	if err == nil {
		return false
	}
	var u *herdr.HerdrUnreachable
	if !errors.As(err, &u) {
		return false
	}
	return errors.Is(u.Err, fs.ErrNotExist) ||
		errors.Is(u.Err, syscall.ENOENT) ||
		errors.Is(u.Err, syscall.ECONNREFUSED)
}

func canonicalOrOriginal(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func SameWorkdir(cwd, projectPath string) bool {
	return canonicalOrOriginal(cwd) == canonicalOrOriginal(projectPath)
}

func isInvisibleFormatChar(r rune) bool {
	switch {
	case r == 0x061c, r == 0xfeff:
		return true
	case r >= 0x200b && r <= 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2060 && r <= 0x2064:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func ValidBotName(name string) bool {
	n := utf8.RuneCountInString(name)
	if n < 1 || n > 32 {
		return false
	}
	if strings.HasPrefix(name, " ") || strings.HasSuffix(name, " ") || strings.Contains(name, "  ") {
		return false
	}
	for _, r := range name {
		if (unicode.IsSpace(r) && r != ' ') || unicode.IsControl(r) || isInvisibleFormatChar(r) {
			return false
		}
		if r == '@' || r == ',' || r == ':' || r == ';' {
			return false
		}
	}
	return true
}

func ImportedName(raw string, used map[string]struct{}) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	count := 0
	for _, r := range raw {
		if unicode.IsSpace(r) || r == '@' || r == ',' || r == ':' || r == ';' {
			continue
		}
		if count >= 32 {
			break
		}
		b.WriteRune(r)
		count++
	}
	base := b.String()
	if !ValidBotName(base) {
		base = "default-bot"
	}
	if _, exists := used[base]; !exists {
		return base
	}
	for n := 2; n <= 9999; n++ {
		suffix := fmt.Sprintf("-%d", n)
		room := 32 - utf8.RuneCountInString(suffix)
		if room < 0 {
			room = 0
		}
		candidate := takeRunes(base, room) + suffix
		if ValidBotName(candidate) {
			if _, exists := used[candidate]; !exists {
				return candidate
			}
		}
	}
	return "default-" + strings.ToLower(takeRunes(db.NewULID(), 8))
}

func RefuseDefaultSession(bot db.Bot) error {
	if bot.HerdrSession != nil && *bot.HerdrSession == DefaultSessionName {
		return ports.NewLcConflict("default_session", map[string]any{
			"bot_id":  bot.ID,
			"message": "這顆是從你自己的 herdr default session 匯入的，daemon 只觀察、不替它開或關 pane：要重啟請在那個終端裡自己做。",
		})
	}
	return nil
}

func agentKind(agent herdr.AgentInfo) (string, bool) {
	if agent.Agent == nil {
		return "", false
	}
	switch strings.ToLower(*agent.Agent) {
	case "claude":
		return "claude", true
	case "codex":
		return "codex", true
	case "grok":
		return "grok", true
	default:
		return "", false
	}
}

func agentCwd(agent herdr.AgentInfo) (string, bool) {
	if agent.ForegroundCwd != nil && strings.TrimSpace(*agent.ForegroundCwd) != "" {
		return *agent.ForegroundCwd, true
	}
	if agent.Cwd != nil && strings.TrimSpace(*agent.Cwd) != "" {
		return *agent.Cwd, true
	}
	return "", false
}

func agentDisplayName(agent herdr.AgentInfo) string {
	if agent.Name != nil && strings.TrimSpace(*agent.Name) != "" {
		return *agent.Name
	}
	return "default-bot"
}

func sameStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func confirmedAgent(ctx context.Context, client DefaultSessionHerdr, listed herdr.AgentInfo, kind, projectPath string) *herdr.AgentInfo {
	live, err := client.AgentGet(ctx, listed.PaneID)
	if err != nil {
		slog.Debug("default session: could not confirm the listed agent", "pane", listed.PaneID, "error", err)
		return nil
	}
	if live == nil {
		return nil
	}
	liveKind, ok := agentKind(*live)
	if !ok || liveKind != kind {
		return nil
	}
	cwd, ok := agentCwd(*live)
	if !ok || !SameWorkdir(cwd, projectPath) {
		return nil
	}
	if live.PaneID != listed.PaneID ||
		live.WorkspaceID != listed.WorkspaceID ||
		live.TabID != listed.TabID ||
		!sameStringPtr(live.TerminalID, listed.TerminalID) ||
		!sameStringPtr(HerdrSessionID(*live), HerdrSessionID(listed)) {
		return nil
	}
	return live
}

func liveLocalProjects(ctx context.Context, store *db.CoreStore) ([]db.Project, error) {
	var out []db.Project
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT id FROM projects WHERE deleted_at IS NULL AND host = ? AND handed_off_to IS NULL`, localHostName)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			p, err := db.ProjectByID(ctx, q, id)
			if err != nil {
				return err
			}
			if p != nil {
				out = append(out, *p)
			}
		}
		return nil
	})
	return out, err
}

func liveDefaultSessionBots(ctx context.Context, store *db.CoreStore) ([]db.Bot, error) {
	var out []db.Bot
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT id FROM bots WHERE deleted_at IS NULL AND herdr_session = ?`, DefaultSessionName)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			b, err := db.Fetch[db.Bot](ctx, q, id)
			if err != nil {
				return err
			}
			if b != nil {
				out = append(out, *b)
			}
		}
		return nil
	})
	return out, err
}

var errAmbiguousIdentity = errors.New("ambiguous default-session identity")

func ensureImportedBot(
	ctx context.Context,
	deps DefaultSessionDeps,
	project db.Project,
	agent herdr.AgentInfo,
	agentName, kind string,
) (db.Bot, bool, error) {
	native := HerdrSessionID(agent)
	var ids []string
	err := deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(
			ctx,
			`SELECT DISTINCT b.id FROM bots b JOIN runs r ON r.bot_id=b.id
			 WHERE b.project_id=? AND b.deleted_at IS NULL AND b.herdr_session=? AND (b.kind=? OR (?='claude' AND b.kind='muse-claude'))
			   AND r.herdr_session=? AND (
			     (? IS NOT NULL AND r.native_session_id=?) OR
			     (r.state IN ('starting','running','stopping') AND r.pane_id=?
			      AND r.native_session_id IS NULL))`,
			project.ID, DefaultSessionName, kind, kind, DefaultSessionName, native, native, agent.PaneID,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return db.Bot{}, false, err
	}
	if len(ids) > 1 {
		return db.Bot{}, false, errAmbiguousIdentity
	}
	if len(ids) == 1 {
		var bot *db.Bot
		err := deps.Store.Read(func(q db.CoreConn) error {
			var rerr error
			bot, rerr = db.Fetch[db.Bot](ctx, q, ids[0])
			return rerr
		})
		if err != nil {
			return db.Bot{}, false, err
		}
		if bot == nil {
			return db.Bot{}, false, errors.New("imported bot disappeared")
		}
		return *bot, false, nil
	}

	botID := db.NewULID()
	name, err := deps.Projection.CreateImportedBot(ctx, project.ID, botID, agentName, kind, func(used map[string]struct{}) string {
		return ImportedName(agentName, used)
	})
	if err != nil {
		return db.Bot{}, false, err
	}
	var bot *db.Bot
	err = deps.Store.Read(func(q db.CoreConn) error {
		var rerr error
		bot, rerr = db.Fetch[db.Bot](ctx, q, botID)
		return rerr
	})
	if err != nil {
		return db.Bot{}, false, err
	}
	if bot == nil {
		return db.Bot{}, false, errors.New("imported bot was not projected")
	}
	slog.Debug("default-session bot config created", "bot", name, "agent", agentName)
	return *bot, true, nil
}

type nativeKey struct {
	kind   string
	native string
}

func clearSleepForRunningRun(ctx context.Context, q db.CoreConn, runID string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM bot_sleeps WHERE bot_id = (SELECT bot_id FROM runs WHERE id = ? AND state = 'running')`, runID)
	return err
}

func emitJSONEvent(ctx context.Context, sink ports.EventSink, kind string, botID *string, data map[string]any) {
	if sink == nil {
		return
	}
	raw, err := serdejson.MarshalSortedString(data)
	if err != nil {
		return
	}
	_, _ = sink.Emit(ctx, ports.EventEnvelope{
		Kind:        kind,
		BotID:       botID,
		PayloadJSON: raw,
	})
}

func SyncDefaultSession(ctx context.Context, deps DefaultSessionDeps) error {
	if deps.Isolated {
		return nil
	}
	if deps.DefaultSync != nil {
		if err := deps.DefaultSync.Lock(ctx); err != nil {
			return err
		}
		defer deps.DefaultSync.Unlock()
	}

	if err := deps.Herdr.Ping(ctx); err != nil {
		if deps.Host != nil {
			deps.Host.SetDefaultConnected(ctx, false)
		}
		return err
	}
	if deps.Host != nil {
		deps.Host.SetDefaultConnected(ctx, true)
	}

	agents, err := deps.Herdr.AgentList(ctx)
	if err != nil {
		return fmt.Errorf("default session agent.list failed: %w", err)
	}
	projects, err := liveLocalProjects(ctx, deps.Store)
	if err != nil {
		return err
	}

	seenBots := map[string]struct{}{}
	nativeIDs := map[nativeKey]struct{}{}
	ambiguousNativeIDs := map[nativeKey]struct{}{}
	for _, agent := range agents {
		if native := HerdrSessionID(agent); native != nil {
			kind, _ := agentKind(agent)
			key := nativeKey{kind: kind, native: *native}
			if _, exists := nativeIDs[key]; exists {
				ambiguousNativeIDs[key] = struct{}{}
			} else {
				nativeIDs[key] = struct{}{}
			}
		}
	}

	for _, listed := range agents {
		if listed.PaneID == "" {
			continue
		}
		kind, ok := agentKind(listed)
		if native := HerdrSessionID(listed); native != nil {
			if _, amb := ambiguousNativeIDs[nativeKey{kind: kind, native: *native}]; amb {
				continue
			}
		}
		if !ok {
			continue
		}
		agentName := agentDisplayName(listed)
		cwd, ok := agentCwd(listed)
		if !ok {
			continue
		}
		var project *db.Project
		for i := range projects {
			if SameWorkdir(cwd, projects[i].Path) {
				p := projects[i]
				project = &p
				break
			}
		}
		if project == nil {
			continue
		}

		var occupiedBotID string
		var occupiedNative *string
		var hasOccupied bool
		err := deps.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(
				ctx,
				`SELECT r.bot_id, r.native_session_id FROM runs r JOIN bots b ON b.id=r.bot_id
				 WHERE b.project_id=? AND b.deleted_at IS NULL AND r.herdr_session=? AND r.pane_id=?
				 AND r.state IN ('starting','running','stopping') LIMIT 1`,
				project.ID, DefaultSessionName, listed.PaneID,
			)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				return rows.Err()
			}
			hasOccupied = true
			return rows.Scan(db.StrictDests(&occupiedBotID, &occupiedNative)...)
		})
		if err != nil {
			return err
		}
		if hasOccupied && occupiedNative != nil {
			listedNative := HerdrSessionID(listed)
			if listedNative == nil || *listedNative != *occupiedNative {
				seenBots[occupiedBotID] = struct{}{}
				continue
			}
		}

		bot, created, err := ensureImportedBot(ctx, deps, *project, listed, agentName, kind)
		if errors.Is(err, errAmbiguousIdentity) {
			slog.Warn("default session: two bots match one agent; skipping it this pass", "agent", agentName, "pane", listed.PaneID)
			continue
		}
		if err != nil {
			return err
		}
		botID := bot.ID
		seenBots[botID] = struct{}{}

		if err := syncOneAgent(ctx, deps, *project, bot, created, listed, kind); err != nil {
			return err
		}
	}

	defaultBots, err := liveDefaultSessionBots(ctx, deps.Store)
	if err != nil {
		return err
	}
	for _, bot := range defaultBots {
		if _, seen := seenBots[bot.ID]; seen {
			continue
		}
		var run *db.Run
		err := deps.Store.Read(func(q db.CoreConn) error {
			var rerr error
			run, rerr = activeRunForBot(ctx, q, bot.ID)
			return rerr
		})
		if err != nil {
			return err
		}
		if run == nil {
			continue
		}
		stillThere := true
		if run.PaneID != nil && *run.PaneID != "" {
			got, gerr := deps.Herdr.AgentGet(ctx, *run.PaneID)
			if gerr != nil {
				slog.Warn("default session: could not ask herdr if the agent is still there; leaving the run this pass", "bot", bot.Name, "error", gerr)
				stillThere = true
			} else {
				stillThere = got != nil
			}
		}
		if stillThere {
			continue
		}
		if deps.Host != nil {
			deps.Host.MarkRunExited(ctx, run.ID, "agent not found in default session")
		}
	}
	return nil
}

func syncOneAgent(
	ctx context.Context,
	deps DefaultSessionDeps,
	project db.Project,
	bot db.Bot,
	created bool,
	listed herdr.AgentInfo,
	kind string,
) error {
	if deps.BotLock != nil {
		guard, err := deps.BotLock.LockBot(ctx, bot.ID)
		if err != nil {
			return err
		}
		defer guard.Unlock()
	}

	confirmed := confirmedAgent(ctx, deps.Herdr, listed, kind, project.Path)
	if confirmed == nil {
		return nil
	}
	agent := *confirmed
	native := HerdrSessionID(agent)
	if native == nil && (agent.TerminalID == nil || *agent.TerminalID == "") {
		var sleeping bool
		err := deps.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, `SELECT EXISTS(SELECT 1 FROM bot_sleeps WHERE bot_id=?)`, bot.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				var v int64
				if err := rows.Scan(db.StrictDests(&v)...); err != nil {
					return err
				}
				sleeping = v != 0
			}
			return rows.Err()
		})
		if err != nil {
			return err
		}
		if sleeping {
			return nil
		}
	}

	agentName := agentDisplayName(agent)
	status := string(agent.AgentStatus.Normalized())
	var active *db.Run
	err := deps.Store.Read(func(q db.CoreConn) error {
		var rerr error
		active, rerr = activeRunForBot(ctx, q, bot.ID)
		return rerr
	})
	if err != nil {
		return err
	}

	if active != nil {
		run := *active
		if run.HerdrSession != nil && *run.HerdrSession != DefaultSessionName {
			return nil
		}
		if (run.NativeSessionID != nil && !sameStringPtr(run.NativeSessionID, native)) ||
			(run.NativeSessionID == nil && (run.PaneID == nil || *run.PaneID != agent.PaneID)) {
			return nil
		}
		keepStatus := false
		if kinds.Harness(kind) == "claude" && status == "working" && run.PaneID != nil && *run.PaneID == agent.PaneID && deps.Host != nil {
			report := deps.Host.ClaudeWorkingReport(ctx, run)
			keepStatus = report == ClaudeWorkingIdle || report == ClaudeWorkingUnknown
		}
		var statusArg *string
		if !keepStatus {
			s := status
			statusArg = &s
		}
		err := deps.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(
				ctx,
				`UPDATE runs SET pane_id=?, workspace_id=?, tab_id=?, agent_status=COALESCE(?, agent_status), agent_name=?,
				 herdr_session=?, native_session_id=COALESCE(native_session_id, ?), terminal_id=COALESCE(?, terminal_id), adopted=1,
				 state=CASE WHEN state='starting' THEN 'running' ELSE state END,
				 ended_at=NULL WHERE id=?`,
				agent.PaneID, agent.WorkspaceID, agent.TabID, statusArg, agentName,
				DefaultSessionName, native, agent.TerminalID, run.ID,
			)
			if err != nil {
				return err
			}
			return clearSleepForRunningRun(ctx, q, run.ID)
		})
		if err != nil {
			return err
		}
		if deps.Host != nil {
			if run.PaneID != nil && *run.PaneID != agent.PaneID {
				deps.Host.UnwatchPaneOnSession(ctx, localHostName, DefaultSessionName, *run.PaneID)
			}
			deps.Host.WatchPaneOnSession(ctx, localHostName, DefaultSessionName, agent.PaneID)
			if bot.Kind == "codex" {
				deps.Host.ScheduleCodexNoticeCapture(bot.ID, run.ID)
			}
		}
	} else {
		runID := db.NewULID()
		now := nowMillisRFC3339(deps.Clock)
		err := deps.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(
				ctx,
				`INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, tab_id, adopted,
				 agent_name, herdr_session, native_session_id, terminal_id, started_at, agent_status_since)
				 VALUES (?,?,'running',?,?,?,?,1,?,?,?,?,?,?)`,
				runID, bot.ID, status, agent.WorkspaceID, agent.PaneID, agent.TabID,
				agentName, DefaultSessionName, native, agent.TerminalID, now, now,
			)
			if err != nil {
				return err
			}
			return clearSleepForRunningRun(ctx, q, runID)
		})
		if err != nil {
			return err
		}
		if deps.Host != nil {
			deps.Host.WatchPaneOnSession(ctx, localHostName, DefaultSessionName, agent.PaneID)
			if bot.Kind == "codex" {
				deps.Host.ScheduleCodexNoticeCapture(bot.ID, runID)
			}
		}
	}

	if created {
		bid := bot.ID
		emitJSONEvent(ctx, deps.Sink, "bot_changed", &bid, map[string]any{"bot_id": bot.ID})
		emitJSONEvent(ctx, deps.Sink, "project_changed", nil, map[string]any{"project_id": project.ID})
		slog.Info("imported default-session agent", "bot", bot.Name, "kind", bot.Kind, "project", project.Label, "agent", agentName)
	}
	if deps.Sink != nil {
		_ = deps.Sink.BotStatusChanged(ctx, bot.ID)
	}
	return nil
}
