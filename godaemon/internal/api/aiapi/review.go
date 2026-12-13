package aiapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/changelogtext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/review"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	localHost    = "local"
	maxBodyChars = 8000
	agmAsk       = "請判斷並回報：\n" +
		"- 哪些條目對 agents-manager 有用（對到 daemon 的哪個模組、目前繞路的哪一段可以拿掉）\n" +
		"- 哪些可能弄壞現有整合（API 變更、拿掉的功能、需不需要停 server）\n" +
		"- 哪些繞路修不到、仍要保留\n\n" +
		"驗證通過才向我申請升級窗口；升級與重啟 herdr server 一律要核准，不自動執行。\n"
)

type Review struct {
	Service *review.Service
	Store   *db.CoreStore
	Lookup  changelogtext.Lookup
	Behind  func(kind, host string) (string, bool)
	Assign  func(ctx context.Context, in patrol.AssignRequest) (map[string]any, error)
	Triage  *Triage
}

var apiSource = "api"

type reviewState struct {
	State         string  `json:"state"`
	AssignmentID  *string `json:"assignment_id"`
	TargetBotName *string `json:"target_bot_name"`
	AskedAt       *string `json:"asked_at"`
	AnsweredAt    *string `json:"answered_at"`
	Result        *string `json:"result"`
	Source        *string `json:"source,omitempty"`
	Model         *string `json:"model,omitempty"`
	Error         *string `json:"error,omitempty"`
}

type reviewBody struct {
	_    struct{} `serde:"ReviewIn"`
	Auto bool     `json:"auto" serde:"default"`
	Kind *string  `json:"kind"`
	Host *string  `json:"host"`
	From *string  `json:"from"`
	To   *string  `json:"to"`
	Deep *bool    `json:"deep"`
}

func reviewKind(kind *string) (string, error) {
	k := strings.TrimSpace(text(kind))
	switch k {
	case "":
		return "claude", nil
	case "claude", "codex", "herdr", "agy", "grok":
		return k, nil
	}
	return "", bad(fmt.Sprintf("kind 只收 claude、codex、herdr、agy 或 grok，收到 `%s`", k))
}

func failed(err error) error { return upstream(err.Error()) }

func (rt *Runtime) useReady(ctx context.Context, useCase string) (bool, error) {
	cfg, err := rt.stored()
	if err != nil {
		return false, err
	}
	state, ok := cfg.ClaudeUseState(useCase)
	if !ok || !state.Enabled || !cfg.ClaudeAPI.Enabled {
		return false, nil
	}
	_, err = rt.Keys.ReadKey(ctx, cfg.ClaudeAPI.KeyFile)
	return err == nil, nil
}

func (rt *Runtime) autoReady(ctx context.Context, kind string) (bool, error) {
	cfg, err := rt.stored()
	if err != nil || !cfg.ChangelogTranslate.Enabled || !cfg.ChangelogTranslate.Auto {
		return false, err
	}
	if triageledger.Supported(kind) {
		return rt.useReady(ctx, releasetriage.UseCase)
	}
	return rt.useReady(ctx, review.UseCase)
}

func (v *Review) triageState(ctx context.Context, kind, version string) (*reviewState, error) {
	if !triageledger.Supported(kind) {
		return nil, nil
	}
	row, err := triageledger.Get(ctx, v.Store, kind, version)
	if err != nil {
		return nil, failed(err)
	}
	if row == nil {
		return nil, nil
	}
	var doc map[string]any
	if len(row.Verdicts) > 0 {
		_ = serdejson.Unmarshal(row.Verdicts, &doc)
	}
	analysis, _ := doc["analysis"].(map[string]any)
	out := &reviewState{State: "pending", AskedAt: &row.CreatedAt}
	if model, ok := analysis["model"].(string); ok {
		out.Model = &model
	}
	if analysis["source"] == "api" {
		out.Source = &apiSource
	}
	switch row.Status {
	case triageledger.StatusJudged, triageledger.StatusPublished, triageledger.StatusEmpty:
		var lines []string
		verdicts, _ := doc["verdicts"].([]any)
		for _, entry := range verdicts {
			verdict, _ := entry.(map[string]any)
			if verdict["verdict"] != "none" {
				name, _ := verdict["verdict"].(string)
				reason, _ := verdict["reason"].(string)
				lines = append(lines, "["+name+"] "+reason)
			}
		}
		if len(lines) == 0 {
			lines = []string{"沒有需要處理的項目。"}
		}
		result := strings.Join(lines, "\n") + "\n來源：共用上游分診；只做解析，未實測、未查程式碼。"
		out.State, out.AnsweredAt, out.Result = "done", &row.UpdatedAt, &result
	case triageledger.StatusFailed:
		why, ok := analysis["error"].(string)
		if !ok {
			why = "分診失敗，請重試"
		}
		out.State, out.AnsweredAt, out.Error = "failed", &row.UpdatedAt, &why
	}
	return out, nil
}

func (v *Review) recordState(rec review.Record) *reviewState {
	out := &reviewState{
		State: review.LiveState(rec, v.Service.Clock.Now()), AskedAt: &rec.AskedAt, AnsweredAt: rec.AnsweredAt, Result: rec.Result,
		Source: &apiSource, Model: rec.Model, Error: rec.ErrorKind,
	}
	if out.State == "" {
		out.State = "failed"
		if out.Error == nil {
			why := "interrupted"
			out.Error = &why
		}
	}
	return out
}

func (v *Review) apiState(ctx context.Context, kind, to string) *reviewState {
	if rec, ok := review.Load(ctx, v.Service.Files, v.Service.DataDir, kind, to); ok {
		return v.recordState(rec)
	}
	return nil
}

func (v *Review) state(ctx context.Context, kind, to string) (*reviewState, error) {
	if state, err := v.triageState(ctx, kind, to); err != nil || state != nil {
		return state, err
	}
	bot, err := v.botState(ctx, kind, to)
	if err != nil {
		return nil, err
	}
	if api := v.apiState(ctx, kind, to); api != nil && (api.State != "failed" || bot.State == "none") {
		return api, nil
	}
	return bot, nil
}

func reviewRequestID(kind, to string) string {
	if kind == "herdr" {
		return "agm-herdr-update-" + to
	}
	return "agm-" + kind + "-release-" + to
}

func reviewButtonID(kind, to string) string {
	if kind == "herdr" {
		return reviewRequestID(kind, to)
	}
	return reviewRequestID(kind, to) + "-ui"
}

func (v *Review) byRequest(ctx context.Context, crid string) (out *supervisorinbox.Assignment, err error) {
	err = v.Store.Read(func(q db.CoreConn) error {
		out, err = supervisorinbox.AssignmentByCRID(ctx, q, crid)
		return err
	})
	if err != nil {
		return nil, failed(err)
	}
	return out, nil
}

func (v *Review) latest(ctx context.Context, a *supervisorinbox.Assignment) (*supervisorinbox.Assignment, error) {
	err := v.Store.Read(func(q db.CoreConn) error {
		for range 50 {
			if a.FollowupAssignmentID == nil {
				return nil
			}
			next, err := supervisorinbox.AssignmentByID(ctx, q, *a.FollowupAssignmentID)
			if err != nil || next == nil {
				return err
			}
			a = next
		}
		return nil
	})
	if err != nil {
		return nil, failed(err)
	}
	return a, nil
}

func (v *Review) bot(ctx context.Context, id string) (out *db.Bot, err error) {
	err = v.Store.Read(func(q db.CoreConn) error {
		out, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return out, err
}

func (v *Review) botName(ctx context.Context, id string) (*string, error) {
	b, err := v.bot(ctx, id)
	if err != nil {
		return nil, failed(err)
	}
	if b == nil {
		return nil, nil
	}
	return &b.Name, nil
}

func (v *Review) row(ctx context.Context, stmt, arg string, dst ...any) (found bool, err error) {
	err = v.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, arg)
		if err != nil {
			return err
		}
		defer rows.Close()
		if found = rows.Next(); found {
			if err := rows.Scan(db.StrictDests(dst...)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return false, failed(err)
	}
	return found, nil
}

func (v *Review) assignmentState(ctx context.Context, a *supervisorinbox.Assignment) (*reviewState, error) {
	name, err := v.botName(ctx, a.TargetBotID)
	if err != nil {
		return nil, err
	}
	switch {
	case a.Status == "completed":
		return &reviewState{State: "done", AssignmentID: &a.ID, TargetBotName: name, AskedAt: &a.CreatedAt, AnsweredAt: a.CompletedAt, Result: a.Result}, nil
	case slices.Contains(supervisorinbox.OpenStates, a.Status):
		return &reviewState{State: "pending", AssignmentID: &a.ID, TargetBotName: name, AskedAt: &a.CreatedAt}, nil
	}
	return nil, nil
}

func (v *Review) botState(ctx context.Context, kind, to string) (*reviewState, error) {
	requests := []string{reviewButtonID(kind, to), reviewRequestID(kind, to)}
	for _, crid := range requests {
		a, err := v.byRequest(ctx, crid)
		if err != nil {
			return nil, err
		}
		if a == nil {
			continue
		}
		if a, err = v.latest(ctx, a); err != nil {
			return nil, err
		}
		if state, err := v.assignmentState(ctx, a); err != nil || state != nil {
			return state, err
		}
	}
	for _, crid := range requests {
		var id, asked string
		var botID, turn *string
		found, err := v.row(ctx, "SELECT id, bot_id, notify_turn_id, created_at FROM supervisor_inbox WHERE event_key LIKE ? ORDER BY created_at DESC LIMIT 1",
			"%:crid:"+crid, &id, &botID, &turn, &asked)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		out := &reviewState{State: "pending", AssignmentID: &id, AskedAt: &asked}
		if botID != nil {
			if out.TargetBotName, err = v.botName(ctx, *botID); err != nil {
				return nil, err
			}
		}
		turnID := strings.TrimSpace(text(turn))
		if turnID == "" {
			return out, nil
		}
		var answer, at string
		if _, err = v.row(ctx, "SELECT content, created_at FROM messages WHERE turn_id = ? AND role = 'assistant' ORDER BY created_at DESC, rowid DESC LIMIT 1",
			turnID, &answer, &at); err != nil {
			return nil, err
		}
		if answer = strings.TrimSpace(answer); answer != "" {
			out.State, out.AnsweredAt, out.Result = "done", &at, &answer
		}
		return out, nil
	}
	return &reviewState{State: "none"}, nil
}

func (v *Review) agmFile(name string) string {
	return filepath.Join(v.Service.DataDir, "supervisor", "AGM", name)
}

func (v *Review) readText(ctx context.Context, path string) string {
	raw, err := v.Service.Files.ReadFile(ctx, path, 0)
	if err != nil || !utf8.Valid(raw) {
		return ""
	}
	return string(raw)
}

func (v *Review) taskHead(ctx context.Context, kind string) string {
	if kind == "herdr" {
		return "AGM 交辦：herdr 出新版了，請解析這一版對 agents-manager 的影響。\n\n" + agmAsk
	}
	places := []string{v.agmFile(taskFile(kind))}
	if dir, err := os.Getwd(); err == nil {
		places = append(places, filepath.Join(dir, "scripts", "ops", taskFile(kind)))
	}
	for _, path := range places {
		if body := v.readText(ctx, path); strings.TrimSpace(body) != "" {
			return body
		}
	}
	return ""
}

func taskFile(kind string) string { return kind + "-release-task.md" }

func versionsDir(kind string) string {
	if kind != "claude" {
		return ""
	}
	if dir := os.Getenv("CLAUDE_VERSIONS_DIR"); strings.TrimSpace(dir) != "" {
		return dir
	}
	return os.Getenv("HOME") + "/.local/share/claude/versions"
}

func (v *Review) job(ctx context.Context, kind, to string, found changelog.Reply) review.Job {
	body := strings.TrimSpace(review.ChangelogBody(found.Sections))
	if r := []rune(body); len(r) > maxBodyChars {
		body = string(r[:maxBodyChars]) + "…（已截斷，其餘見連結）"
	}
	job := review.Job{Kind: kind, To: to, Changelog: body, SourceURL: found.SourceURL, Criteria: review.CriteriaOf(v.taskHead(ctx, kind))}
	if from := text(found.FromVersion); from != to {
		job.From = from
	}
	return job
}

func (v *Review) ledgerVersion(ctx context.Context, kind string) string {
	if kind != "codex" && kind != "agy" && kind != "grok" {
		return ""
	}
	version, _ := triageledger.MaxVersion(ctx, v.Store, kind)
	return text(version)
}

func (v *Review) hint(ctx context.Context, host, kind string) string {
	if kind == "herdr" {
		version, _ := v.Behind(kind, host)
		return version
	}
	return v.ledgerVersion(ctx, kind)
}

func getReview(rt *Runtime, r *http.Request) (map[string]any, error) {
	var kindArg, hostArg, from, toArg *string
	if err := readQuery(r, axumjson.Option("kind", &kindArg), axumjson.Option("host", &hostArg), axumjson.Option("from", &from), axumjson.Option("to", &toArg)); err != nil {
		return nil, err
	}
	kind, err := reviewKind(kindArg)
	if err != nil {
		return nil, err
	}
	v, ctx := rt.Review, r.Context()
	host := localHost
	if hostArg != nil {
		host = *hostArg
	}
	to, ok := triageledger.VersionString(text(toArg))
	if !ok {
		to = v.hint(ctx, host, kind)
	}
	if to == "" {
		to = text(v.Lookup(ctx, host, kind, "", "").InstalledVersion)
	}
	if strings.TrimSpace(to) == "" {
		return map[string]any{"kind": kind, "version": nil, "review": reviewState{State: "none"}}, nil
	}
	auto, err := rt.autoReady(ctx, kind)
	if err != nil {
		return nil, err
	}
	var state *reviewState
	if !triageledger.Supported(kind) && v.Service.Ready(ctx) {
		state = &reviewState{State: "none"}
		if rec, ok := v.Service.LoadJob(ctx, v.job(ctx, kind, to, v.Lookup(ctx, host, kind, text(from), to))); ok {
			state = v.recordState(rec)
		}
	} else if state, err = v.state(ctx, kind, to); err != nil {
		return nil, err
	}
	return map[string]any{"kind": kind, "version": to, "review": state, "auto": auto}, nil
}

func postReview(rt *Runtime, r *http.Request) (map[string]any, error) {
	var b reviewBody
	if err := readJSON(r, &b); err != nil {
		return nil, err
	}
	return rt.review(r.Context(), b)
}

func (rt *Runtime) review(ctx context.Context, b reviewBody) (map[string]any, error) {
	kind, err := reviewKind(b.Kind)
	if err != nil {
		return nil, err
	}
	if b.Auto {
		if ready, err := rt.autoReady(ctx, kind); err != nil {
			return nil, err
		} else if !ready {
			return map[string]any{"skipped": true}, nil
		}
	}
	v := rt.Review
	triage := false
	if triageledger.Supported(kind) {
		if triage, err = rt.useReady(ctx, releasetriage.UseCase); err != nil {
			return nil, err
		}
		if triage && v.Triage.Service.AnalysisGap() != "" {
			return nil, errOnlyRustKnows
		}
	}
	host := localHost
	if b.Host != nil {
		host = *b.Host
	}
	hint, ok := triageledger.VersionString(text(b.To))
	if !ok {
		hint = v.hint(ctx, host, kind)
	}
	found := v.Lookup(ctx, host, kind, text(b.From), hint)
	to := hint
	if found.InstalledVersion != nil {
		to = *found.InstalledVersion
	}
	if to == "" {
		return nil, ports.NewLcConflict("this host does not report a version yet", map[string]any{"reason": "no_version", "kind": kind, "host": host, "error": found.Error})
	}
	if !triage {
		state, err := v.triageState(ctx, kind, to)
		if err != nil {
			return nil, err
		}
		if triage = state != nil; triage && v.Triage.Service.AnalysisGap() != "" {
			return nil, errOnlyRustKnows
		}
	}
	if triage {
		return v.startTriage(ctx, kind, to, found, b.Auto)
	}
	if kind == "herdr" && v.Service.Ready(ctx) {
		return v.analyse(ctx, kind, to, found, b.Auto)
	}
	if b.Auto {
		return map[string]any{"skipped": true}, nil
	}
	current := v.state
	if b.Deep != nil && *b.Deep {
		current = v.botState
	}
	state, err := current(ctx, kind, to)
	if err != nil {
		return nil, err
	}
	if state.State != "none" && state.State != "failed" {
		return map[string]any{
			"kind": kind, "version": to, "from_version": found.FromVersion, "duplicate": true, "review": state, "sections": len(found.Sections),
		}, nil
	}
	return v.dispatch(ctx, kind, to, found)
}

func (v *Review) analyse(ctx context.Context, kind, to string, found changelog.Reply, auto bool) (map[string]any, error) {
	job := v.job(ctx, kind, to, found)
	started, err := v.Service.Start(ctx, job, auto)
	if err != nil {
		return nil, upstream("無法儲存 API 影響分析：" + rustio.Format(err))
	}
	rec, ok := review.LoadFingerprint(ctx, v.Service.Files, v.Service.DataDir, review.Fingerprint(job, v.Service.Config(ctx)))
	if !ok {
		rec, ok = review.Load(ctx, v.Service.Files, v.Service.DataDir, kind, to)
	}
	state := &reviewState{}
	if ok {
		state = v.recordState(rec)
	}
	return map[string]any{
		"kind": kind, "version": to, "from_version": found.FromVersion, "duplicate": started == review.Existing, "mode": "api",
		"review": state, "sections": len(found.Sections),
	}, nil
}

func (v *Review) target(ctx context.Context) *db.Bot {
	ids := []string{os.Getenv("AGM_RELEASE_BOT")}
	var runtime map[string]any
	if serdejson.UnmarshalString(v.readText(ctx, v.agmFile("runtime.json")), &runtime) == nil {
		for _, key := range []string{"release_bot_id", "responder_bot_id"} {
			id, _ := runtime[key].(string)
			ids = append(ids, id)
		}
	}
	if b, err := responder.ResponderBot(ctx, v.Store); err == nil && b != nil {
		ids = append(ids, b.ID)
	}
	watcher := ""
	if sup, err := store.GetOrInit(ctx, v.Store); err == nil && sup != nil {
		watcher = text(sup.BotID)
	}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id == "" || id == watcher {
			continue
		}
		if b, err := v.bot(ctx, id); err == nil && b != nil && b.DeletedAt == nil {
			return b
		}
	}
	return nil
}

func (v *Review) nextRequest(ctx context.Context, kind, to string) (string, *string, error) {
	base := reviewButtonID(kind, to)
	head, err := v.byRequest(ctx, base)
	if err != nil || head == nil {
		return base, nil, err
	}
	tail, err := v.latest(ctx, head)
	if err != nil {
		return "", nil, err
	}
	for n := 2; n < 1000; n++ {
		crid := fmt.Sprintf("%s-r%d", base, n)
		used, err := v.byRequest(ctx, crid)
		if err != nil {
			return "", nil, err
		}
		if used == nil {
			return crid, &tail.ID, nil
		}
	}
	return base + "-r" + db.Now(), &tail.ID, nil
}

func (v *Review) dispatch(ctx context.Context, kind, to string, found changelog.Reply) (map[string]any, error) {
	target := v.target(ctx)
	if target == nil {
		return nil, ports.NewLcConflict("nobody is configured to take this", map[string]any{
			"reason":  "no_target",
			"message": "找不到要派給誰：AGM_RELEASE_BOT、runtime.json 的 release_bot_id 或 responder_bot_id 都沒設（巡檢自己不能收交辦）。到 AGM 設定裡指定協調者，或等排程處理。",
		})
	}
	task := v.taskHead(ctx, kind)
	if task == "" {
		return nil, ports.NewLcConflict("the release task file is not installed", map[string]any{
			"reason":  "no_task_file",
			"message": fmt.Sprintf("找不到 %s（AGM 目錄或 repo 的 scripts/ops/ 都沒有）。照 scripts/ops/README.md 安裝之後再按一次。", taskFile(kind)),
		})
	}
	crid, followUp, err := v.nextRequest(ctx, kind, to)
	if err != nil {
		return nil, err
	}
	if _, err := v.Assign(ctx, patrol.AssignRequest{
		TargetBotID: target.ID, Text: review.TaskText(task, to, text(found.FromVersion), review.ChangelogBody(found.Sections), found.SourceURL, versionsDir(kind)),
		ClientRequestID: crid, FollowUpOf: followUp, ExpectsReview: true,
	}); err != nil {
		return nil, err
	}
	state, err := v.botState(ctx, kind, to)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"kind": kind, "version": to, "from_version": found.FromVersion, "target_bot_id": target.ID, "target_bot_name": target.Name,
		"duplicate": false, "review": state, "sections": len(found.Sections),
	}, nil
}
