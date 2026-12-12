package deploynow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	RequestFile     = "daemon-update.now.json"
	LogFile         = "daemon-update.log"
	LastAttemptFile = "daemon-swap.last.json"
	DecisionFile    = "daemon-update.decision.json"
	KickScript      = "bin/daemon-update-kick.sh"
	LaunchdLabel    = "com.agm.daemon-update"
	SystemdUnit     = "com.agm.daemon-update.service"

	UnknownSHA = "unknown"

	DaemonSwapActor = "service(daemon-swap)"

	decisionStaleSecs     int64 = 15 * 60
	decisionCandidatesMax       = 20
	commitListMax               = 30
	fetchEvery                  = 5 * time.Minute
	fetchTaskName               = "deploy status git fetch"
)

type Ctx struct {
	Repo    string
	AgmDir  string
	LiveSHA string
}

func AgmDir(dataDir string) string { return filepath.Join(dataDir, "supervisor", "AGM") }

func RepoDir(exe string) string {
	for d := exe; d != ""; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			if st, err := os.Stat(filepath.Join(d, "daemon", "Cargo.toml")); err == nil && st.Mode().IsRegular() {
				return d
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return filepath.Join(os.Getenv("HOME"), "project/agents-manager")
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

type Service struct {
	Store   *db.CoreStore
	Git     Git
	Actions Actions
	FS      ports.LocalFS
	Spawner Spawner
	Safety  func(ctx context.Context) (map[string]any, error)
	Emit    func(kind string, payload map[string]any)
	Exe     func() string
	DataDir string
	LiveSHA string

	startMu   sync.Mutex
	fetchMu   sync.Mutex
	fetchedAt time.Time
}

func (s *Service) Ctx() Ctx {
	return Ctx{Repo: RepoDir(s.Exe()), AgmDir: AgmDir(s.DataDir), LiveSHA: s.LiveSHA}
}

func (s *Service) gitText(ctx context.Context, repo string, args ...string) (string, error) {
	o, err := s.Git.Run(ctx, repo, args...)
	if err != nil {
		return "", err
	}
	if !o.Success() {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(lossy(o.Stderr)))
	}
	return strings.TrimSpace(lossy(o.Stdout)), nil
}

func (s *Service) commitSHA(ctx context.Context, repo, rev string) (string, bool) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", false
	}
	sha, err := s.gitText(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	return sha, err == nil && sha != ""
}

func (s *Service) codeChanged(ctx context.Context, repo, from, to string) (bool, error) {
	o, err := s.Git.Run(ctx, repo, append([]string{"diff", "--quiet", from, to, "--"}, policy.BuildInputs...)...)
	if err != nil {
		return false, err
	}
	switch {
	case o.Exited && o.Code == 0:
		return false, nil
	case o.Exited && o.Code == 1:
		return true, nil
	}
	return false, fmt.Errorf("git diff %s %s: %s", from, to, strings.TrimSpace(lossy(o.Stderr)))
}

type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

type Behind struct {
	LiveSHA     string
	LiveFull    string
	TargetSHA   string
	Total       uint64
	CodeCommits uint64
	CodeChanged bool
	Commits     []Commit
}

func (b Behind) JSON() map[string]any {
	return map[string]any{
		"live_sha":          b.LiveSHA,
		"live_full":         b.LiveFull,
		"target_sha":        b.TargetSHA,
		"target_short":      short(b.TargetSHA),
		"behind":            b.Total,
		"code_commits":      b.CodeCommits,
		"code_changed":      b.CodeChanged,
		"commits":           b.Commits,
		"commits_truncated": b.Total > uint64(len(b.Commits)),
	}
}

func (b Behind) Info() ports.DeployBehindInfo {
	return ports.DeployBehindInfo{Behind: int(b.Total), CodeCommits: int(b.CodeCommits), HeadSHA: b.TargetSHA, LiveSHA: b.LiveSHA}
}

func short(sha string) string { return sha[:min(len(sha), 8)] }

func count(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *Service) Behind(ctx context.Context, repo, live string) (Behind, error) {
	if s.Git == nil {
		return Behind{}, errors.New("目前無法讀取部署版本")
	}
	if live == "" || live == UnknownSHA {
		return Behind{}, errors.New("這顆 binary 建置時拿不到 git，說不出是哪一版")
	}
	liveFull, ok := s.commitSHA(ctx, repo, live)
	if !ok {
		return Behind{}, fmt.Errorf("線上的 %s 不在 %s", live, repo)
	}
	target, ok := s.commitSHA(ctx, repo, "origin/main")
	if !ok {
		return Behind{}, fmt.Errorf("%s 讀不到 origin/main", repo)
	}
	span := liveFull + ".." + target
	total, err := s.gitText(ctx, repo, "rev-list", "--count", span)
	if err != nil {
		return Behind{}, err
	}
	code, err := s.gitText(ctx, repo, append([]string{"rev-list", "--count", span, "--"}, policy.BuildInputs...)...)
	if err != nil {
		return Behind{}, err
	}
	changed, err := s.codeChanged(ctx, repo, liveFull, target)
	if err != nil {
		return Behind{}, err
	}
	log, err := s.gitText(ctx, repo, "log", fmt.Sprintf("-%d", commitListMax), "--format=%h%x1f%s", span)
	if err != nil {
		return Behind{}, err
	}
	commits := []Commit{}
	for _, l := range strings.Split(log, "\n") {
		if sha, subject, ok := strings.Cut(strings.TrimSuffix(l, "\r"), "\x1f"); ok {
			commits = append(commits, Commit{SHA: sha, Subject: subject})
		}
	}
	return Behind{LiveSHA: live, LiveFull: liveFull, TargetSHA: target, Total: count(total), CodeCommits: count(code), CodeChanged: changed, Commits: commits}, nil
}

func (s *Service) DeployBehind(ctx context.Context) (ports.DeployBehindInfo, error) {
	c := s.Ctx()
	b, err := s.Behind(ctx, c.Repo, c.LiveSHA)
	if err != nil {
		return ports.DeployBehindInfo{}, err
	}
	return b.Info(), nil
}

func (s *Service) InProgress(ctx context.Context, agmDir string) (map[string]any, error) {
	if req := s.readRequest(ctx, agmDir); req != nil {
		return map[string]any{"kind": "requested", "sha": req["sha"], "requested_at": req["requested_at"]}, nil
	}
	now := db.Now()
	for _, resource := range maint.Resources {
		l, err := store.LeaseByResource(ctx, s.Store, resource)
		if err != nil {
			return nil, upstream(err.Error())
		}
		if l != nil && l.HeldAt(now) {
			return map[string]any{"kind": "lease", "resource": resource, "owner": l.Owner, "expires_at": l.ExpiresAt}, nil
		}
	}
	return nil, nil
}

func (s *Service) readObject(ctx context.Context, path string) map[string]any {
	raw, err := s.FS.ReadFile(ctx, path, 0)
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

func (s *Service) readRequest(ctx context.Context, agmDir string) map[string]any {
	v := s.readObject(ctx, filepath.Join(agmDir, RequestFile))
	sha, ok := v["sha"].(string)
	if sha = strings.TrimSpace(sha); !ok || sha == "" || strings.Contains(sha, " ") {
		return nil
	}
	return v
}

func text(v map[string]any, key string) (string, bool) {
	s, _ := v[key].(string)
	s = strings.TrimSpace(s)
	return s, s != ""
}

func pick(v map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys)+2)
	for _, k := range keys {
		out[k] = nil
		if t, ok := text(v, k); ok {
			out[k] = t
		}
	}
	return out
}

func (s *Service) LastAttempt(ctx context.Context, agmDir string) map[string]any {
	v := s.readObject(ctx, filepath.Join(agmDir, LastAttemptFile))
	if _, ok := text(v, "sha"); !ok {
		return nil
	}
	if _, ok := text(v, "outcome"); !ok {
		return nil
	}
	return pick(v, "sha", "live_sha", "started_at", "finished_at", "outcome", "stage", "reason", "detail", "supervisor_rule")
}

func (s *Service) AutoDecision(ctx context.Context, agmDir, now string) map[string]any {
	v := s.readObject(ctx, filepath.Join(agmDir, DecisionFile))
	if _, ok := text(v, "outcome"); !ok {
		return nil
	}
	at, _ := text(v, "checked_at")
	checked, ok := rstime.ParseRFC3339(at)
	if !ok {
		return nil
	}
	out := pick(v, "checked_at", "next_check_at", "outcome", "stage", "detail", "message", "head_sha", "live_sha", "target_sha")
	candidates := []map[string]any{}
	list, _ := v["candidates"].([]any)
	for _, item := range list {
		if len(candidates) == decisionCandidatesMax {
			break
		}
		c, _ := item.(map[string]any)
		sha, okSHA := text(c, "sha")
		state, okState := text(c, "state")
		if okSHA && okState {
			candidates = append(candidates, map[string]any{"sha": sha, "state": state})
		}
	}
	out["candidates"] = candidates
	if cur, ok := rstime.ParseRFC3339(now); ok && cur.SecsSince(checked) > decisionStaleSecs {
		out["stale"] = true
	}
	return out
}

func (s *Service) RequestedFor(ctx context.Context, a store.Approval) bool {
	if a.DecidedBy == nil || *a.DecidedBy != DaemonSwapActor {
		return false
	}
	req := s.readRequest(ctx, AgmDir(s.DataDir))
	if req == nil || a.TargetCommit == nil {
		return false
	}
	sha, _ := text(req, "sha")
	commit := strings.TrimSpace(*a.TargetCommit)
	return len(commit) >= 7 && len(sha) >= 7 && (strings.HasPrefix(sha, commit) || strings.HasPrefix(commit, sha))
}

func (s *Service) workingBots(ctx context.Context) any {
	v, err := s.Safety(ctx)
	if err != nil || v["working"] == nil {
		return []any{}
	}
	return v["working"]
}

func (s *Service) kickReady(ctx context.Context, agmDir string) map[string]any {
	path := filepath.Join(agmDir, KickScript)
	raw, err := s.FS.ReadFile(ctx, path, 0)
	if err == nil && !utf8.Valid(raw) {
		err = errors.New("stream did not contain valid UTF-8")
	}
	switch {
	case err != nil:
		return map[string]any{"reason": "kick_not_installed", "path": path,
			"message": fmt.Sprintf("找不到 %s（%v）：例行更新沒有裝，立即部署也沒有東西可以叫", path, err)}
	case strings.Contains(string(raw), RequestFile):
		return nil
	}
	return map[string]any{"reason": "kick_outdated", "path": path,
		"message": "裝好的 daemon-update-kick.sh 還不認得「立即部署」：先照 scripts/ops/README.md install 新版"}
}

func (s *Service) MaybeFetch(repo string) {
	if s.Git == nil {
		return
	}
	s.fetchMu.Lock()
	if !s.fetchedAt.IsZero() && time.Since(s.fetchedAt) < fetchEvery {
		s.fetchMu.Unlock()
		return
	}
	s.fetchedAt = time.Now()
	s.fetchMu.Unlock()
	s.Spawner.Go(context.Background(), fetchTaskName, func(ctx context.Context) {
		if err := s.Actions.FetchMain(ctx, repo); err != nil {
			slog.Warn("deploy status: git fetch failed; using the local origin/main", "repo", repo, "error", err)
		}
	})
}

func orNull(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

func (s *Service) Status(ctx context.Context) (map[string]any, error) {
	c := s.Ctx()
	s.MaybeFetch(c.Repo)
	diff, diffErr := s.Behind(ctx, c.Repo, c.LiveSHA)
	running, err := s.InProgress(ctx, c.AgmDir)
	if err != nil {
		return nil, err
	}
	out := diff.JSON()
	if diffErr != nil {
		out = map[string]any{"live_sha": c.LiveSHA, "code_changed": false, "behind": 0, "commits": []Commit{}, "error": diffErr.Error()}
	}
	out["running"] = orNull(running)
	out["working"] = s.workingBots(ctx)
	out["log_path"] = filepath.Join(c.AgmDir, LogFile)
	out["kick_ready"] = s.kickReady(ctx, c.AgmDir) == nil
	out["last_attempt"] = orNull(s.LastAttempt(ctx, c.AgmDir))
	out["auto_decision"] = orNull(s.AutoDecision(ctx, c.AgmDir, db.Now()))
	return out, nil
}

func RefuseBotCaller(h http.Header) error {
	if len(h.Values("X-AM-Bot-Id")) > 0 || len(h.Values("X-AM-Bot-Token")) > 0 {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "ui_only",
			"message": "立即部署只給使用者；帶 bot 身份標頭的呼叫端不接受，bot 要重建請照 SPEC §18.10 申請核准"}}
	}
	return nil
}

func upstream(msg string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}

func unavailable(body map[string]any) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnavailable, Body: body}
}

func (s *Service) Start(ctx context.Context, sha *string) (map[string]any, error) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	c := s.Ctx()
	logPath := filepath.Join(c.AgmDir, LogFile)
	requestPath := filepath.Join(c.AgmDir, RequestFile)
	running, err := s.InProgress(ctx, c.AgmDir)
	if err != nil {
		return nil, err
	}
	if running != nil {
		return nil, ports.NewLcConflict("deploy_in_progress", map[string]any{"running": running,
			"message": "已經有部署在跑（或在等安全窗口），這一下沒有再開一趟", "log_path": logPath})
	}
	if why := s.kickReady(ctx, c.AgmDir); why != nil {
		return nil, unavailable(why)
	}
	diff, err := s.Behind(ctx, c.Repo, c.LiveSHA)
	if err != nil {
		return nil, ports.NewLcConflict("status_unknown", map[string]any{"message": err.Error()})
	}
	target := diff.TargetSHA
	if sha != nil {
		if want := strings.TrimSpace(*sha); want != "" {
			full, ok := s.commitSHA(ctx, c.Repo, want)
			if !ok {
				return nil, ports.NewLcConflict("unknown_commit", map[string]any{"sha": want, "message": want + " 不是這個 repo 的 commit"})
			}
			target = full
		}
	}
	onMain, err := s.Git.Run(ctx, c.Repo, "merge-base", "--is-ancestor", target, diff.TargetSHA)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if !onMain.Success() {
		return nil, ports.NewLcConflict("target_not_on_main", map[string]any{"sha": target, "origin_main": diff.TargetSHA,
			"message": "要部署的 commit 不在 origin/main 上"})
	}
	forward, err := s.Git.Run(ctx, c.Repo, "merge-base", "--is-ancestor", diff.LiveFull, target)
	if err != nil {
		return nil, upstream(err.Error())
	}
	switch {
	case forward.Success():
	case forward.Exited && forward.Code == 1:
		return nil, ports.NewLcConflict("target_older_than_live", map[string]any{"sha": target, "live_sha": c.LiveSHA,
			"message": fmt.Sprintf("線上版本 %s 不是要部署的 %s 的祖先或同一顆，無法保證不是降版；請重新載入後確認。", diff.LiveFull, target)})
	default:
		return nil, upstream(fmt.Sprintf("git merge-base --is-ancestor %s %s: %s", diff.LiveFull, target, strings.TrimSpace(lossy(forward.Stderr))))
	}
	changed, err := s.codeChanged(ctx, c.Repo, diff.LiveFull, target)
	if err != nil {
		return nil, upstream(err.Error())
	}
	if !changed {
		return nil, ports.NewLcConflict("nothing_to_deploy", map[string]any{"sha": target, "live_sha": c.LiveSHA,
			"message": "線上那顆到這個 commit 之間只動到不進 binary 的檔，不用重建"})
	}
	if err := s.writeRequest(ctx, requestPath, map[string]any{"sha": target, "live_sha": c.LiveSHA, "requested_at": db.Now(), "requested_by": "ui"}); err != nil {
		return nil, unavailable(map[string]any{"reason": "request_write_failed", "message": err.Error(), "retryable": true})
	}
	if err := s.Actions.Kick(ctx); err != nil {
		s.undo(ctx, requestPath, fmt.Sprintf("叫不起 %s：%v", LaunchdLabel, err))
		return nil, unavailable(map[string]any{"reason": "kick_start_failed",
			"message": fmt.Sprintf("叫不起例行更新（%s）：%v", LaunchdLabel, err), "retryable": true})
	}
	_, _ = supervisorinbox.AddNote(ctx, s.Store, "deploy_now", map[string]any{"sha": target, "live_sha": c.LiveSHA})
	s.Emit("supervisor_changed", map[string]any{"deploy_now": map[string]any{"sha": target}})
	slog.Info("deploy now requested from the UI", "sha", target, "live", c.LiveSHA)
	return map[string]any{
		"started":      true,
		"sha":          target,
		"short":        short(target),
		"live_sha":     c.LiveSHA,
		"log_path":     logPath,
		"request_path": requestPath,
	}, nil
}

func (s *Service) writeRequest(ctx context.Context, path string, v map[string]any) error {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		return err
	}
	return s.Actions.WriteRequest(ctx, path, raw)
}

func (s *Service) undo(ctx context.Context, path, why string) {
	_ = s.Actions.RemoveRequest(context.WithoutCancel(ctx), path)
	slog.Warn("deploy now did not start", "why", why)
}
