package botops

import (
	"context"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const (
	sourceSessionSQL = `SELECT native_session_id, transcript_path FROM runs
          WHERE bot_id = ? AND native_session_id IS NOT NULL AND native_session_id != ''
          ORDER BY started_at DESC, rowid DESC LIMIT 1`
	sourceTranscriptSQL = `SELECT transcript_path FROM runs
          WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL AND transcript_path != ''
          ORDER BY started_at DESC, rowid DESC LIMIT 1`
	liveBotNamesSQL = "SELECT name FROM bots WHERE project_id = ? AND deleted_at IS NULL"
	noteSeenSQL     = "SELECT 1 FROM messages WHERE conversation_id = ? AND role = 'system' AND content = ? LIMIT 1"
	latestRunSQL    = "SELECT id FROM runs WHERE bot_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1"

	forkSuffix  = "-fork"
	maxBotName  = 32
	forkPlanned = "planned"
	forkCreated = "created"
	forkStarted = "started"
	forkFailed  = "failed"

	pointForkAfterBotChanged racepoint.Point = "fork_after_bot_changed"
)

var (
	errNotInConfig = errors.New("not-in-config")
	forkLock       = make(chan struct{}, 1)
)

type forkReq struct {
	_               struct{} `serde:"ForkReq"`
	Name            *string  `json:"name" serde:"default"`
	ClientRequestID *string  `json:"client_request_id" serde:"default"`
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func defaultForkName(source string) string {
	base := []rune(source)
	return string(base[:min(len(base), maxBotName-len(forkSuffix))]) + forkSuffix
}

func forkBot(ctx context.Context, rt *Runtime, q request) (map[string]any, error) {
	var req forkReq
	if err := apicore.DecodeOptionalBody(q.Request, &req); err != nil {
		return nil, err
	}
	requestID := trimmed(req.ClientRequestID)
	if requestID == "" {
		requestID = db.NewULID()
	} else if v, err := apicore.ValidateRequestID("client_request_id", requestID); err != nil {
		return nil, err
	} else {
		requestID = v
	}
	requested := trimmed(req.Name)

	select {
	case forkLock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	admitted := false
	defer func() {
		if !admitted {
			<-forkLock
		}
	}()
	op, err := admitFork(ctx, rt, q.id, requestID, requested)
	if err != nil {
		return nil, err
	}
	admitted = true
	return apicore.Detach(ctx, rt.Tasks, op.targetBotID, func(bg context.Context) (map[string]any, error) {
		defer func() { <-forkLock }()
		return finishFork(bg, rt, op)
	})
}

func admitFork(ctx context.Context, rt *Runtime, id, requestID, requested string) (*forkOp, error) {
	op, err := loadForkOp(ctx, rt, requestID)
	if err != nil {
		return nil, err
	}
	if op == nil {
		return planFork(ctx, rt, id, requestID, requested)
	}
	if op.sourceBotID != id || op.requestedName != requested {
		return nil, conflict("request_mismatch", map[string]any{"client_request_id": requestID,
			"message": "這個 client_request_id 已經用在另一個 fork 請求（來源或名字不同）。要再 fork 一次請換一個 id。"})
	}
	if err := rt.RefuseHandedOff(ctx, op.sourceBotID); err != nil {
		return nil, err
	}
	return op, nil
}

func planFork(ctx context.Context, rt *Runtime, id, requestID, requested string) (*forkOp, error) {
	source, err := botRow(ctx, rt, id)
	if err != nil {
		return nil, err
	}
	if source.DeletedAt != nil {
		return nil, notFound("bot")
	}
	if source.ManagedBy == "child" {
		return nil, conflict("fork_child", map[string]any{"message": "子 agent 不能 fork：它的 pane 與帳號環境是母 agent 開的。請 fork 它的母 bot。"})
	}
	if err := lcaux.RefuseDefaultSession(*source); err != nil {
		return nil, err
	}
	if err := rt.RefuseHandedOff(ctx, source.ID); err != nil {
		return nil, err
	}
	sessionID, err := forkableSession(ctx, rt, source)
	if err != nil {
		return nil, err
	}
	wanted := requested
	if wanted == "" {
		wanted = defaultForkName(source.Name)
	}
	if !lcaux.ValidBotName(wanted) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "bot name: " + config.BotNameRule}
	}
	op := &forkOp{requestID: requestID, sourceBotID: source.ID, requestedName: requested, targetBotID: db.NewULID(),
		sessionID: sessionID, name: wanted, state: forkPlanned}
	return op, op.insert(ctx, rt)
}

func forkableSession(ctx context.Context, rt *Runtime, source *db.Bot) (string, error) {
	type session struct {
		id         string
		transcript *string
	}
	from, err := read(rt, func(q db.CoreConn) (*session, error) {
		var s session
		found, err := scanRow(ctx, q, sourceSessionSQL, []any{source.ID}, &s.id, &s.transcript)
		if err != nil || !found {
			return nil, err
		}
		return &s, nil
	})
	if err != nil {
		return "", err
	}
	if from == nil {
		return "", conflict("no_session", map[string]any{
			"message": source.Name + " 還沒有可以接續的對話（沒有記到 session），先跟它說過話再 fork。"})
	}
	if _, why := start.ForkArgsByKind(source.Kind, from.id); why != "" {
		return "", conflict(why, map[string]any{"kind": source.Kind})
	}
	project, err := fetch[db.Project](ctx, rt, source.ProjectID)
	if err != nil {
		return "", err
	}
	if project == nil {
		return "", notFound("project")
	}
	if project.Host == dbview.LocalHost && trimmed(from.transcript) != "" {
		if _, err := os.Stat(*from.transcript); err != nil {
			return "", conflict("transcript_missing", map[string]any{"session_id": from.id, "transcript_path": *from.transcript})
		}
	}
	if kinds.Harness(source.Kind) != "claude" {
		return from.id, nil
	}
	recorded, err := read(rt, func(q db.CoreConn) ([]string, error) {
		return scanAll[string](ctx, q, sourceTranscriptSQL, source.ID, from.id)
	})
	if err != nil {
		return "", err
	}
	if len(recorded) == 0 || strings.TrimSpace(recorded[0]) == "" {
		return "", conflict("no_source_transcript", map[string]any{"session_id": from.id,
			"message": source.Name + " 的對話檔位置沒有記下來，fork 無法確認新身份底下找得到這段對話，所以不建立。"})
	}
	return from.id, nil
}

func finishFork(ctx context.Context, rt *Runtime, op *forkOp) (map[string]any, error) {
	source, err := botRow(ctx, rt, op.sourceBotID)
	if err != nil {
		return nil, err
	}
	guard, err := rt.Locks.LockBot(ctx, op.targetBotID)
	if err != nil {
		return nil, up(err)
	}
	defer guard.Unlock()
	if op.state == forkPlanned {
		if err := createForkTarget(ctx, rt, op, source); err != nil {
			return nil, err
		}
	}
	if op.state == forkCreated {
		err = launchFork(ctx, rt, op, source)
	} else {
		err = refuseDeletedTarget(ctx, rt, op)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"bot_id": op.targetBotID, "name": op.name,
		"forked_from": map[string]any{"bot_id": op.sourceBotID, "session_id": op.sessionID},
		"run_id":      op.runID, "start_error": op.startError,
	}, nil
}

func createForkTarget(ctx context.Context, rt *Runtime, op *forkOp, source *db.Bot) error {
	names, err := read(rt, func(q db.CoreConn) ([]string, error) {
		return scanAll[string](ctx, q, liveBotNamesSQL, source.ProjectID)
	})
	if err != nil {
		return err
	}
	wanted, used := op.name, op.name
	err = rt.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		p := projectEntry(cfg, source.ProjectID)
		if p == nil {
			return errNotInConfig
		}
		if i := botIndex(p, op.targetBotID); i >= 0 {
			used = p.Bots[i].Name
			return nil
		}
		at := botIndex(p, source.ID)
		if at < 0 {
			return errNotInConfig
		}
		taken := func(n string) bool {
			return slices.Contains(names, n) || slices.ContainsFunc(p.Bots, func(b config.BotCfg) bool { return b.Name == n })
		}
		used = wanted
		if taken(wanted) {
			used = promote.NextFreeName(wanted, taken)
		}
		p.Bots = slices.Insert(slices.Clone(p.Bots), at+1, forkedEntry(p.Bots[at], op.targetBotID, used))
		return nil
	})
	if errors.Is(err, errNotInConfig) {
		return conflict("not_in_config", map[string]any{"bot_id": source.ID})
	}
	if err != nil {
		return up(err)
	}
	op.name = used
	rt.Emit("bot_changed", map[string]any{"bot_id": op.targetBotID})
	racepoint.Hit(ctx, pointForkAfterBotChanged, op.targetBotID)
	if err := noteFork(ctx, rt, op, source); err != nil {
		return err
	}
	return op.settle(ctx, rt, forkCreated, nil, nil)
}

func forkedEntry(src config.BotCfg, id, name string) config.BotCfg {
	if src.Model != nil {
		m := runaux.CanonicalModel(src.Kind, *src.Model)
		src.Model = &m
	}
	src.Args, src.Env = slices.Clone(src.Args), maps.Clone(src.Env)
	src.ID, src.Name = &id, name
	src.ManagerUse, src.Autostart = true, false
	src.Role, src.Track, src.RuntimeOverride, src.ForkFrom = nil, nil, nil, nil
	src.HerdrSession, src.CreateRequestID, src.CreateFingerprint = nil, nil, nil
	return src
}

func noteFork(ctx context.Context, rt *Runtime, op *forkOp, source *db.Bot) error {
	conv, err := db.EnsureConversationID(ctx, rt.Store, op.targetBotID)
	if err != nil {
		return nil
	}
	note := fmt.Sprintf("從 %s fork 出來：接續它到目前為止的完整對話脈絡（%s session `%s`），之後各走各的。分叉前的訊息請到 %s 看。",
		source.Name, source.Kind, op.sessionID, source.Name)
	seen, err := read(rt, func(q db.CoreConn) ([]int64, error) { return scanAll[int64](ctx, q, noteSeenSQL, conv, note) })
	if err != nil {
		return err
	}
	if len(seen) == 0 {
		if err := rt.InsertSystemNote(ctx, conv, note); err != nil {
			slog.Warn("the fork note was not written", "bot", op.targetBotID, "error", err)
		}
	}
	return nil
}

func launchFork(ctx context.Context, rt *Runtime, op *forkOp, source *db.Bot) error {
	runID, startError, err := startForkTarget(ctx, rt, op)
	if err != nil {
		return err
	}
	if startError != nil {
		slog.Warn("forked bot was created but did not start", "source", source.Name, "fork", op.name, "error", *startError)
	}
	state := forkFailed
	if runID != nil {
		state = forkStarted
	}
	return op.settle(ctx, rt, state, runID, startError)
}

func refuseDeletedTarget(ctx context.Context, rt *Runtime, op *forkOp) error {
	target, err := fetch[db.Bot](ctx, rt, op.targetBotID)
	if err != nil {
		return err
	}
	if target == nil || target.DeletedAt != nil {
		return conflict("fork_target_deleted", map[string]any{"bot_id": op.targetBotID, "client_request_id": op.requestID})
	}
	return nil
}

func latestRun(ctx context.Context, rt *Runtime, botID string) (*db.Run, error) {
	return read(rt, func(q db.CoreConn) (*db.Run, error) {
		var id string
		found, err := scanRow(ctx, q, latestRunSQL, []any{botID}, &id)
		if err != nil || !found {
			return nil, err
		}
		return db.Fetch[db.Run](ctx, q, id)
	})
}

func startForkTarget(ctx context.Context, rt *Runtime, op *forkOp) (runID, startError *string, err error) {
	existing, err := latestRun(ctx, rt, op.targetBotID)
	if err != nil {
		return nil, nil, err
	}
	if existing != nil {
		switch existing.State {
		case "starting", "running", "stopping":
			if _, err := botRow(ctx, rt, op.targetBotID); err != nil {
				return nil, nil, err
			}
			if rt.Starter.RunAlive(ctx, *existing) {
				return &existing.ID, nil, nil
			}
		default:
			if existing.NativeSessionID != nil {
				return &existing.ID, nil, nil
			}
			why := fmt.Sprintf("啟動結果未能確認：既有 run `%s` 已是 `%s` 且沒有 session 記錄；為避免重複分岔，沒有再次啟動。請檢查這顆 bot，必要時手動啟動。", existing.ID, existing.State)
			return nil, &why, nil
		}
	}
	run, err := rt.Starter.RestartStart(ctx, op.targetBotID, ports.StartOpts{ForkSession: &op.sessionID, ForkSourceBot: &op.sourceBotID}, nil)
	if err != nil {
		why := reconcile.LcDebug(err)
		return nil, &why, nil
	}
	return &run, nil, nil
}
