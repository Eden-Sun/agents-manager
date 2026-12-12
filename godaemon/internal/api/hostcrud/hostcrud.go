package hostcrud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const LocalHost = "local"

var hostNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type Project struct {
	ID    *string `json:"id"`
	Label string  `json:"label"`
	Host  string  `json:"-"`
}

type Manager interface {
	Apply(cfgs []hosts.HostCfg) []string
	Remove(name string) bool
	Reconnect(ctx context.Context, name string) (bool, string, bool)
	WaitFor(ctx context.Context, name string) (bool, string, bool)
}

type ConfigStore interface {
	Get() (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type Env struct {
	Store              ConfigStore
	Hosts              Manager
	LiveProjects       func(ctx context.Context) ([]Project, error)
	BotsNeedingCleanup func(ctx context.Context, host string) ([]string, error)
	Emit               func(ctx context.Context, kind string, payload any)
	EmitDaemonStatus   func(ctx context.Context)
	RefreshTools       func(ctx context.Context, host string) (map[string]any, error)
	BackupList         func(ctx context.Context, host string) (map[string]any, error)
	BaselinePlan       func(ctx context.Context, host string) (map[string]any, error)
	BaselineApply      func(ctx context.Context, host, planRev string, ids *[]string) (map[string]any, error)
	BaselineRestore    func(ctx context.Context, host, backupID string) (map[string]any, error)
}

var (
	ErrHostNotFound   = errors.New("host_not_found")
	ErrHostSuperseded = errors.New("host_superseded")
	ErrBackupList     = errors.New("backup_list_failed")
)

func (h *Handlers) refreshTools(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if h.env.RefreshTools == nil {
		writeErr(w, http.StatusServiceUnavailable, "", map[string]any{"error": "unavailable", "reason": "not_wired", "what": "tools_refresh", "retryable": false})
		return
	}
	out, err := h.env.RefreshTools(r.Context(), name)
	if err != nil {
		h.hostErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handlers) baselineBackups(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if h.env.BackupList == nil {
		writeErr(w, http.StatusServiceUnavailable, "", map[string]any{"error": "unavailable", "reason": "not_wired", "what": "baseline_backups", "retryable": false})
		return
	}
	out, err := h.env.BackupList(r.Context(), name)
	if err != nil {
		h.hostErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handlers) hostErr(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	switch {
	case errors.Is(err, ErrHostNotFound):
		writeErr(w, http.StatusNotFound, "host", nil)
	case errors.Is(err, ErrHostSuperseded):
		writeErr(w, http.StatusConflict, "host_superseded", map[string]any{"error": "conflict", "reason": "host_superseded"})
	case errors.Is(err, ErrBackupList):
		writeErr(w, http.StatusServiceUnavailable, "", map[string]any{"error": "unavailable", "reason": "backup_list_failed"})
	case errors.As(err, &lc) && lc.Kind == ports.LcUnavailable:
		writeErr(w, http.StatusServiceUnavailable, "", lc.Body)
	case errors.As(err, &lc):
		writeJSON(w, lc.HTTPStatus(), lc.Body)
	default:
		writeErr(w, http.StatusBadGateway, err.Error(), nil)
	}
}

type Handlers struct {
	env Env
}

var hostMutation sync.Mutex

var lockHostConfig = hostMutation.Lock

const (
	pointCreateAfterApply  racepoint.Point = "create_host_after_apply_config"
	pointDeleteAfterRemove racepoint.Point = "delete_host_after_config_remove"
)

const group = "hostcrud"

var current atomic.Pointer[Handlers]

var principalOf = auth.FromContext

func Bind(env Env) { current.Store(&Handlers{env: env}) }

func Unbind() { current.Store(nil) }

func init() {
	deps.RouteWrite(http.MethodPost, "/api/hosts", group, deps.UserOnly, serve((*Handlers).create))
	deps.RouteWrite(http.MethodDelete, "/api/hosts/{name}", group, deps.UserOnly, serve((*Handlers).delete))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/reconnect", group, deps.UserOnly, serve((*Handlers).reconnect))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/tools/refresh", group, deps.UserOnly, serve((*Handlers).refreshTools))
	deps.RouteGroup("/api/hosts/{name}/baseline/backups", group, deps.UserOnly, serve((*Handlers).baselineBackups))
	deps.RouteGroup("/api/hosts/{name}/baseline/plan", group, deps.UserOnly, serve((*Handlers).baselinePlan))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/baseline/apply", group, deps.UserOnly, serve((*Handlers).baselineApply))
	deps.RouteWrite(http.MethodPost, "/api/hosts/{name}/baseline/restore", group, deps.UserOnly, serve((*Handlers).baselineRestore))
}

func serve(fn func(*Handlers, http.ResponseWriter, *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := current.Load()
		if h == nil {
			deps.Proxy(w, r)
			return
		}
		p, ok := principalOf(r.Context())
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "principal_unknown"})
			return
		}
		if p.Kind != auth.User {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "reason": "user_only"})
			return
		}
		fn(h, w, r)
	})
}

type newHost struct {
	Name          string    `json:"name"`
	SSH           string    `json:"ssh"`
	SSHPort       *uint16   `json:"ssh_port"`
	SSHOpts       *[]string `json:"ssh_opts"`
	HerdrSession  *string   `json:"herdr_session"`
	RemotePath    *string   `json:"remote_path"`
	SharedSession *bool     `json:"shared_session"`
}

var errRepointInUse = errors.New("host_repoint_in_use")
var errStillUsed = errors.New("host_still_used_by_projects")

const repointHint = "先移走專案、停止孤兒 bot，並等遠端 bot 目錄清理完成；真的要改就帶 ?confirm=repoint（既有的 run 會留著舊機器的 pane id）"

func HostTargetProblem(ssh, session string) string {
	hostPart := ssh
	if i := strings.LastIndex(ssh, "@"); i >= 0 {
		hostPart = ssh[i+1:]
	}
	if ssh == "" || strings.HasPrefix(ssh, "-") || strings.HasPrefix(hostPart, "-") || strings.ContainsFunc(ssh, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "ssh target must be a host (or user@host / ssh_config alias): no leading `-`, whitespace or control characters"
	}
	ok := len(session) > 0 && len(session) <= 64 && isAlnum(session[0])
	for i := 0; ok && i < len(session); i++ {
		c := session[i]
		ok = isAlnum(c) || c == '.' || c == '_' || c == '-'
	}
	if !ok {
		return "herdr_session must be 1-64 characters of [A-Za-z0-9._-], starting with a letter or digit"
	}
	return ""
}

func isAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func repointsHost(old, nw config.HostCfg) bool {
	return old.SSH != nw.SSH || old.SSHPort != nw.SSHPort || old.HerdrSession != nw.HerdrSession || !slices.Equal(old.SSHOpts, nw.SSHOpts)
}

func findHost(cfg config.Config, name string) (config.HostCfg, bool) {
	for _, h := range cfg.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return config.HostCfg{}, false
}

func (h *Handlers) create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var b newHost
	if rej := decodeBody(r, &b); rej != nil {
		writeJSON(w, rej.status, map[string]any{"error": "bad_request", "message": rej.message})
		return
	}
	if b.Name == LocalHost {
		writeErr(w, http.StatusBadRequest, "`local` is reserved for this machine", nil)
		return
	}
	if !hostNameRE.MatchString(b.Name) {
		writeErr(w, http.StatusBadRequest, "host name must match [a-z][a-z0-9_-]{0,31}", nil)
		return
	}
	ssh := strings.TrimSpace(b.SSH)
	if ssh == "" {
		writeErr(w, http.StatusBadRequest, "ssh target must not be empty", nil)
		return
	}
	sessionWanted := config.DefaultHerdrSession
	if b.HerdrSession != nil && strings.TrimSpace(*b.HerdrSession) != "" {
		sessionWanted = strings.TrimSpace(*b.HerdrSession)
	}
	if why := HostTargetProblem(ssh, sessionWanted); why != "" {
		writeErr(w, http.StatusBadRequest, why, nil)
		return
	}
	var opts []string
	if b.SSHOpts != nil {
		opts = *b.SSHOpts
	}
	if why := hosts.SSHOptsProblem(opts); why != "" {
		writeErr(w, http.StatusBadRequest, why, nil)
		return
	}
	lockHostConfig()
	snap, err := h.env.Store.Get()
	if err != nil {
		hostMutation.Unlock()
		writeErr(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	prev, hasPrev := findHost(snap, b.Name)
	cfg := config.HostCfg{Name: b.Name, SSH: ssh, SSHPort: 22, HerdrSession: config.DefaultHerdrSession}
	if hasPrev {
		cfg.DaemonURL = prev.DaemonURL
		cfg.SSHPort = prev.SSHPort
		cfg.SSHOpts = prev.SSHOpts
		cfg.HerdrSession = prev.HerdrSession
		cfg.RemotePath = prev.RemotePath
		cfg.SharedSession = prev.SharedSession
	}
	if b.SSHPort != nil {
		cfg.SSHPort = *b.SSHPort
	}
	if b.SSHOpts != nil {
		cfg.SSHOpts = *b.SSHOpts
	}
	if b.HerdrSession != nil && strings.TrimSpace(*b.HerdrSession) != "" {
		cfg.HerdrSession = strings.TrimSpace(*b.HerdrSession)
	}
	if b.RemotePath != nil {
		cfg.RemotePath = *b.RemotePath
	}
	if b.SharedSession != nil {
		cfg.SharedSession = *b.SharedSession
	}
	confirm := r.URL.Query().Get("confirm") == "repoint"
	isRepoint := hasPrev && repointsHost(prev, cfg)
	var repointBots []string
	if isRepoint {
		projects, err := h.projectsOn(ctx, b.Name)
		if err != nil {
			hostMutation.Unlock()
			writeErr(w, http.StatusInternalServerError, err.Error(), nil)
			return
		}
		bots, err := h.env.BotsNeedingCleanup(ctx, b.Name)
		if err != nil {
			hostMutation.Unlock()
			writeErr(w, http.StatusInternalServerError, err.Error(), nil)
			return
		}
		if (len(projects) > 0 || len(bots) > 0) && !confirm {
			hostMutation.Unlock()
			writeErr(w, http.StatusConflict, "host still used by projects", repointDetail(b.Name, prev, cfg, projects, bots))
			return
		}
		repointBots = bots
	}
	err = h.env.Store.Update(ctx, func(f *config.Config) error {
		if old, ok := findHost(*f, cfg.Name); !confirm && ok && repointsHost(old, cfg) {
			for _, p := range f.Projects {
				if onHost(p, cfg.Name) {
					return errRepointInUse
				}
			}
		}
		for i := range f.Hosts {
			if f.Hosts[i].Name == cfg.Name {
				f.Hosts[i] = cfg
				return nil
			}
		}
		f.Hosts = append(f.Hosts, cfg)
		return nil
	})
	if err != nil {
		hostMutation.Unlock()
		if errors.Is(err, errRepointInUse) {
			var projects []Project
			if now, gerr := h.env.Store.Get(); gerr == nil {
				for _, p := range now.Projects {
					if onHost(p, cfg.Name) {
						projects = append(projects, Project{ID: p.ID, Label: p.Label})
					}
				}
			}
			writeErr(w, http.StatusConflict, "host still used by projects", repointDetail(b.Name, prev, cfg, projects, repointBots))
			return
		}
		writeCfgErr(w, err)
		return
	}
	now, _ := h.env.Store.Get()
	changed := h.env.Hosts.Apply(toHostCfgs(now.Hosts))
	racepoint.Hit(ctx, pointCreateAfterApply, b.Name)
	hostMutation.Unlock()
	var connected, ok bool
	var msg string
	if slices.Contains(changed, b.Name) {
		connected, msg, ok = h.env.Hosts.WaitFor(ctx, b.Name)
	} else {
		connected, msg, ok = h.env.Hosts.Reconnect(ctx, b.Name)
	}
	if !ok {
		connected, msg = false, "host vanished"
	}
	body := map[string]any{"name": b.Name, "connected": connected, "error": optStr(msg)}
	h.emit(ctx, "host_changed", body)
	if h.env.EmitDaemonStatus != nil {
		h.env.EmitDaemonStatus(ctx)
	}
	writeJSON(w, http.StatusOK, body)
}

func (h *Handlers) delete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("name")
	if name == LocalHost {
		writeErr(w, http.StatusBadRequest, "`local` cannot be removed", nil)
		return
	}
	lockHostConfig()
	defer hostMutation.Unlock()
	projects, err := h.projectsOn(ctx, name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	if len(projects) > 0 {
		writeErr(w, http.StatusConflict, "host still used by projects", map[string]any{"project_id": projects[0].ID})
		return
	}
	pending, err := h.env.BotsNeedingCleanup(ctx, name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error(), nil)
		return
	}
	if len(pending) > 0 {
		writeErr(w, http.StatusConflict, "host has bots requiring cleanup", map[string]any{
			"reason":  "host_bot_cleanup_pending",
			"host":    name,
			"bot_ids": pending,
			"hint":    "先停止孤兒 bot，並等遠端 bot 目錄與 shim 清理完成，再移除主機",
		})
		return
	}
	err = h.env.Store.Update(ctx, func(f *config.Config) error {
		for _, p := range f.Projects {
			if onHost(p, name) {
				return errStillUsed
			}
		}
		f.Hosts = slices.DeleteFunc(f.Hosts, func(x config.HostCfg) bool { return x.Name == name })
		return nil
	})
	if err != nil {
		if errors.Is(err, errStillUsed) {
			var pid *string
			if now, gerr := h.env.Store.Get(); gerr == nil {
				for _, p := range now.Projects {
					if onHost(p, name) {
						pid = p.ID
						break
					}
				}
			}
			writeErr(w, http.StatusConflict, "host still used by projects", map[string]any{"project_id": pid})
			return
		}
		writeCfgErr(w, err)
		return
	}
	racepoint.Hit(ctx, pointDeleteAfterRemove, name)
	h.env.Hosts.Remove(name)
	h.emit(ctx, "project_changed", map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{})
}

func (h *Handlers) reconnect(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	connected, msg, ok := h.env.Hosts.Reconnect(r.Context(), name)
	if !ok {
		writeErr(w, http.StatusNotFound, "host", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "connected": connected, "error": optStr(msg)})
}

func (h *Handlers) projectsOn(ctx context.Context, host string) ([]Project, error) {
	all, err := h.env.LiveProjects(ctx)
	if err != nil {
		return nil, err
	}
	var out []Project
	for _, p := range all {
		if p.Host == host {
			out = append(out, p)
		}
	}
	return out, nil
}

func (h *Handlers) emit(ctx context.Context, kind string, payload any) {
	if h.env.Emit != nil {
		h.env.Emit(ctx, kind, payload)
	}
}

func repointDetail(name string, old, nw config.HostCfg, projects []Project, bots []string) map[string]any {
	if projects == nil {
		projects = []Project{}
	}
	if bots == nil {
		bots = []string{}
	}
	return map[string]any{
		"reason":   "host_repoint_in_use",
		"host":     name,
		"from":     map[string]any{"ssh": old.SSH, "ssh_port": old.SSHPort, "herdr_session": old.HerdrSession},
		"to":       map[string]any{"ssh": nw.SSH, "ssh_port": nw.SSHPort, "herdr_session": nw.HerdrSession},
		"projects": projects,
		"bot_ids":  bots,
		"hint":     repointHint,
	}
}

func toHostCfgs(in []config.HostCfg) []hosts.HostCfg {
	out := make([]hosts.HostCfg, len(in))
	for i, c := range in {
		out[i] = hosts.HostCfg{Name: c.Name, SSH: c.SSH, SSHPort: c.SSHPort, SSHOpts: c.SSHOpts, HerdrSession: c.HerdrSession, RemotePath: c.RemotePath, DaemonURL: c.DaemonURL, SharedSession: c.SharedSession}
	}
	return out
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, status int, msg string, detail map[string]any) {
	switch status {
	case http.StatusBadRequest:
		writeJSON(w, status, map[string]any{"error": "bad_request", "message": msg})
	case http.StatusNotFound:
		writeJSON(w, status, map[string]any{"error": "not_found", "what": msg})
	case http.StatusConflict:
		writeJSON(w, status, ports.NewLcConflict(msg, detail).Body)
	case http.StatusServiceUnavailable:
		if detail == nil {
			detail = map[string]any{}
		}
		w.Header().Set("Retry-After", "10")
		writeJSON(w, status, detail)
	default:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": msg})
	}
}

func writeCfgErr(w http.ResponseWriter, err error) {
	lc := projection.CfgErr(err)
	if lc.Kind == ports.LcUpstream {
		writeErr(w, http.StatusBadGateway, lc.Error(), nil)
		return
	}
	writeJSON(w, lc.HTTPStatus(), lc.Body)
}

type bodyRejection struct {
	status  int
	message string
}

func decodeBody(r *http.Request, v any) *bodyRejection {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return &bodyRejection{http.StatusRequestEntityTooLarge, "Failed to buffer the request body: length limit exceeded"}
	}
	mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if perr != nil || !(mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))) {
		return &bodyRejection{http.StatusUnsupportedMediaType, "Expected request with `Content-Type: application/json`"}
	}
	if !json.Valid(raw) {
		return &bodyRejection{http.StatusBadRequest, "Failed to parse the request body as JSON"}
	}
	if err := serdejson.Unmarshal(raw, v); err != nil {
		return &bodyRejection{http.StatusUnprocessableEntity, "Failed to deserialize the JSON body into the target type: " + strings.TrimPrefix(err.Error(), "serdejson: ")}
	}
	return nil
}

const maxBody = 2 << 20

func onHost(p config.ProjectCfg, name string) bool {
	return p.Host != nil && *p.Host == name
}
