package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botinput"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimepolicy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const localHost = "local"

func init() {
	write(http.MethodPost, "/api/projects", postProject)
	write(http.MethodPatch, "/api/projects/{id}", patchProject)
}

type newProjectIn struct {
	_     struct{} `serde:"NewProject"`
	Path  string   `json:"path"`
	Label *string  `json:"label"`
	Host  *string  `json:"host"`
}

func canonicalPath(p string) (string, error) {
	expanded := p
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("no home dir")
		}
		expanded = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
	}
	c, err := filepath.EvalSymlinks(expanded)
	if err == nil {
		c, err = filepath.Abs(c)
	}
	if err != nil {
		return "", errors.New("project path does not exist: " + expanded)
	}
	return c, nil
}

func defaultLabel(path string) string {
	base := filepath.Base(path)
	if base == "/" || base == "." || base == string(filepath.Separator) {
		return path
	}
	return base
}

func postProject(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Config == nil || rt.Emit == nil {
		return nil, notWired("projects")
	}
	var b newProjectIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	host := localHost
	if b.Host != nil && strings.TrimSpace(*b.Host) != "" {
		host = *b.Host
	}
	if b.Label != nil {
		if e := botinput.CheckProjectLabel(strings.TrimSpace(*b.Label)); e != nil {
			return nil, e
		}
	}
	var path string
	if host == localHost {
		if e := botinput.CheckProjectPath(b.Path); e != nil {
			return nil, e
		}
		c, err := canonicalPath(strings.TrimSpace(b.Path))
		if err != nil {
			return nil, bad(err.Error())
		}
		if e := botinput.CheckIsDir(c); e != nil {
			return nil, e
		}
		path = c
	} else {
		if e := botinput.CheckRemoteProjectPath(b.Path); e != nil {
			return nil, e
		}
		if rt.Hosts == nil {
			return nil, notWired("hosts")
		}
		dir, known, err := rt.Hosts.RemoteCanonicalDir(ctx, host, strings.TrimSpace(b.Path))
		if !known {
			return nil, notFound("host")
		}
		if err != nil {
			var lc *ports.LcError
			if errors.As(err, &lc) && lc.Kind == ports.LcUnavailable {
				return nil, err
			}
			return nil, bad(err.Error())
		}
		path = dir
	}
	label := ""
	if b.Label != nil {
		label = strings.TrimSpace(*b.Label)
	}
	if label == "" {
		label = defaultLabel(path)
	}
	id := db.NewULID()
	ctx, done, err := settle(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := rt.Config.CreateProject(ctx, NewProjectCfg{ID: id, Path: path, Label: label, Host: host}); err != nil {
		if errors.Is(err, ErrDuplicateProject) {
			return nil, conflict("project path already registered", map[string]any{"path": path})
		}
		return nil, projectionErr(err)
	}
	if rt.Projects != nil {
		if p, err := projectByID(ctx, rt.Store, id); err == nil && p != nil {
			rt.Projects.DetectGitHub(ctx, id)
		}
	}
	rt.Emit("project_changed", map[string]any{"project_id": id})
	return map[string]any{"project_id": id}, nil
}

func projectByID(ctx context.Context, s *db.CoreStore, id string) (*db.Project, error) {
	var p *db.Project
	err := s.Read(func(q db.CoreConn) error {
		var err error
		p, err = db.ProjectByID(ctx, q, id)
		return err
	})
	return p, err
}

type patchProjectIn struct {
	_                  struct{}        `serde:"PatchProject"`
	Mode               *string         `json:"mode"`
	ManagerBotID       *string         `json:"manager_bot_id"`
	Label              *string         `json:"label"`
	HandedOffTo        json.RawMessage `json:"handed_off_to" serde:"default"`
	RolePolicy         json.RawMessage `json:"role_policy" serde:"default"`
	Deputy             json.RawMessage `json:"deputy" serde:"default"`
	SpecialistDispatch *bool           `json:"specialist_dispatch" serde:"default"`
	Path               *string         `json:"path" serde:"default"`
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func decodeNumbers(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

var roleNames = map[string]bool{"manager": true, "executor": true, "advisor": true, "specialist": true}

func parseRolePolicy(raw json.RawMessage) (*map[string]runtimepolicy.RuntimeSettings, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(raw) == "null" {
		out := map[string]runtimepolicy.RuntimeSettings{}
		return &out, nil
	}
	v, err := decodeNumbers(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, badValue(map[string]any{"error": "bad_request", "reason": "invalid_role_policy"})
	}
	out := map[string]runtimepolicy.RuntimeSettings{}
	for _, role := range sortedKeys(m) {
		policy := m[role]
		if _, isObj := policy.(map[string]any); !roleNames[role] || !isObj {
			return nil, badValue(map[string]any{"error": "bad_request", "reason": "invalid_role_policy", "role": role})
		}
		s, e := runtimepolicy.ValidateRole(role, policy)
		if e != nil {
			return nil, e
		}
		out[role] = s
	}
	return &out, nil
}

func patchProject(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if rt.Config == nil || rt.Emit == nil || rt.Store == nil {
		return nil, notWired("projects")
	}
	id := r.PathValue("id")
	var b patchProjectIn
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	p := principalOf(ctx)
	userOnly := b.Mode != nil || b.ManagerBotID != nil || len(b.RolePolicy) > 0 || len(b.Deputy) > 0 || b.SpecialistDispatch != nil
	if userOnly && p.Kind != auth.User {
		return nil, forbidden("user_only")
	}
	if p.Kind == auth.Bot && (b.Label != nil || len(b.HandedOffTo) > 0) {
		role, err := store.RoleOfBot(ctx, rt.Store, p.BotID)
		if err != nil {
			return nil, up(err)
		}
		if role == nil {
			return nil, forbidden("user_only")
		}
	}
	var relocate *Relocation
	if b.Path != nil {
		if rt.Relocator == nil {
			return nil, notWired("project_relocate")
		}
		var caller *string
		if p.Kind == auth.Bot {
			caller = &p.BotID
		}
		if err := rt.Relocator.Authorize(ctx, caller); err != nil {
			return nil, err
		}
		rel, err := rt.Relocator.Prepare(ctx, id, *b.Path)
		if err != nil {
			return nil, err
		}
		relocate = rel
		if rel != nil && rel.Release != nil {
			defer rel.Release()
		}
	}
	if b.Mode != nil {
		proj, err := projectByID(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		if proj == nil {
			return nil, notFound("project")
		}
		if rt.ExpertGate == nil {
			return nil, notWired("expert_gate")
		}
		gate := rt.ExpertGate(proj.Host)
		gate.Lock()
		defer gate.Unlock()
	}
	var label *string
	if b.Label != nil {
		l := strings.TrimSpace(*b.Label)
		if l == "" {
			return nil, bad("project label must not be empty")
		}
		if e := botinput.CheckProjectLabel(l); e != nil {
			return nil, e
		}
		label = &l
	}
	var handedOffTo **string
	if len(b.HandedOffTo) > 0 {
		var hp *string
		handedOffTo = &hp
	}
	if present(b.HandedOffTo) {
		var h string
		if json.Unmarshal(b.HandedOffTo, &h) != nil || strings.TrimSpace(h) == "" {
			return nil, bad("handed_off_to must be a non-empty host name or null")
		}
		t := strings.TrimSpace(h)
		hp := &t
		handedOffTo = &hp
	}
	rolePolicy, err := parseRolePolicy(b.RolePolicy)
	if err != nil {
		return nil, err
	}
	var deputy **relay.DeputyCfg
	if len(b.Deputy) > 0 {
		v, err := decodeNumbers(b.Deputy)
		if err != nil {
			return nil, err
		}
		d, err := relay.ParsePatch(v)
		if err != nil {
			return nil, err
		}
		if d != nil {
			if rt.Deputy == nil {
				return nil, notWired("deputy")
			}
			var expert bool
			if b.Mode != nil {
				expert = *b.Mode == "expert"
			} else if proj, err := projectByID(ctx, rt.Store, id); err == nil && proj != nil {
				expert = proj.Mode == "expert"
			}
			if err := rt.Deputy.ValidateTarget(ctx, id, expert, *d); err != nil {
				return nil, err
			}
		}
		deputy = &d
	}
	patch := ProjectPatch{ManagerBotID: b.ManagerBotID, Mode: b.Mode, Label: label, HandedOffTo: handedOffTo,
		RolePolicy: rolePolicy, Deputy: deputy, SpecialistDispatch: b.SpecialistDispatch, Relocate: relocate}
	ctx, done, err := settleContext(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if relocate != nil {
		if err := rt.Relocator.Begin(ctx, id, relocate); err != nil {
			return nil, err
		}
	}
	if err := rt.Config.PatchProject(ctx, id, patch); err != nil {
		if errors.Is(err, ErrNoProject) {
			return nil, notFound("project")
		}
		return nil, projectionErr(err)
	}
	if relocate != nil {
		if err := rt.Relocator.RewriteDB(ctx, id, *relocate); err != nil {
			slog.Error("project path DB rewrite failed; restoring the old path in config", "project_id", id, "error", err)
			restoreCtx, cancelRestore := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
			defer cancelRestore()
			if restore := rt.Config.RestoreProjectPath(restoreCtx, id, *relocate); restore != nil {
				slog.Error("restoring the old project path failed", "project_id", id, "error", restore)
				return nil, upMsg(err.Error() + "；還原也失敗，設定與資料庫可能不一致；重送同一個路徑或重啟 daemon 會把資料庫接著搬完")
			}
			rt.Relocator.Abandon(restoreCtx, *relocate, "config.toml was restored to the old path")
			return nil, upMsg(err.Error())
		}
		slog.Warn("project path changed", "project_id", id, "old", relocate.Old, "new", relocate.New)
	}
	if rt.Projects != nil && ((b.SpecialistDispatch != nil && !*b.SpecialistDispatch) || b.Mode != nil) {
		rt.Projects.WithdrawDisabledSpecialists(ctx, id)
	}
	if handedOffTo != nil {
		var target any
		if *handedOffTo != nil {
			target = **handedOffTo
		}
		slog.Warn("project handoff changed", "project_id", id, "handed_off_to", target)
		if *handedOffTo == nil && rt.Projects != nil {
			rt.Tasks.Go(context.WithoutCancel(ctx), "reconcile project host", func(bg context.Context) {
				p, err := projectByID(bg, rt.Store, id)
				if err != nil {
					slog.Warn("reconcile after taking a project back failed", "project_id", id, "error", err)
					return
				}
				if p == nil {
					return
				}
				if err := rt.Projects.ReconcileHost(bg, p.Host); err != nil {
					slog.Warn("reconcile after taking a project back failed", "host", p.Host, "error", err)
				}
			})
		}
	}
	rt.Emit("project_changed", map[string]any{"project_id": id})
	needsRestart := false
	if b.Mode != nil || b.ManagerBotID != nil {
		running, err := projectHasActiveRun(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		needsRestart = running
	}
	out := map[string]any{"project_id": id, "needs_restart": needsRestart}
	if b.Path != nil {
		proj, err := projectByID(ctx, rt.Store, id)
		if err != nil {
			return nil, up(err)
		}
		if proj == nil {
			out["path"] = nil
		} else {
			out["path"] = proj.Path
		}
	}
	return out, nil
}

const liveProjectBotsSQL = "SELECT id FROM bots WHERE deleted_at IS NULL AND project_id = ? ORDER BY position, created_at"

func projectHasActiveRun(ctx context.Context, s *db.CoreStore, projectID string) (bool, error) {
	found := false
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, liveProjectBotsSQL, projectID)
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
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			run, err := db.ActiveRun(ctx, q, id)
			if err != nil {
				return err
			}
			if run != nil {
				found = true
				return nil
			}
		}
		return nil
	})
	return found, err
}
