package responder

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	RoleSetupMark    = "agm-role-setup:responder"
	patrolBotName    = "AGM"
	responderHandoff = "# AGM 協調者管理摘要\n\n（尚未寫入。權威紀錄在 AG Man 資料庫。）\n"
	seedPersonaSQL   = `UPDATE supervisor_roles SET persona_text=?, persona_hash=?, persona_source='embedded', persona_updated_at=?,
                persona_seed_hash=?, persona_version=persona_version+1, updated_at=?
          WHERE role='responder' AND (persona_text IS NULL OR persona_text='')`
)

var (
	ErrNameTaken  = errors.New("name-taken")
	ErrBotMissing = errors.New("missing")
)

type RoleBotPick struct {
	ProjectIDs   []*string
	KnownBot     *string
	Mark         string
	FreshProject string
	FreshBot     string
	Path         string
	BotName      string
	Identity     string
	Model        string
	Effort       string
	Persona      string
}

type EnvProjector interface {
	IdentityConfigured(ctx context.Context, host, identity string) bool
	CanonicalPath(path string) (string, error)
	EnsureRoleBot(ctx context.Context, pick RoleBotPick) (projectID, botID string, err error)
	MoveBotToProject(ctx context.Context, botID, toProjectID, dropEmptyAtPath string) (moved bool, err error)
}

type EnvDeps struct {
	Store      *db.CoreStore
	FS         ports.LocalFS
	Projector  EnvProjector
	Emit       func(event string, payload map[string]any)
	DataDir    string
	Port       int
	PersonaDoc string
	CLI        []byte
}

type EnvRequest struct {
	Identity *string
	Model    *string
	Effort   *string
}

type EnvResult struct {
	ProjectID string
	BotID     string
	Deployed  Deployed
}

func Dir(dataDir string) string { return filepath.Join(dataDir, "supervisor", BotName) }

func bad(msg string) error { return &ports.LcError{Kind: ports.LcBad, Message: msg} }

func orStored(p *string, stored string) string {
	if t := trimmedPtr(p); t != "" {
		return t
	}
	return stored
}

func EffectivePersona(ctx context.Context, s *db.CoreStore, embedded string) (string, error) {
	if _, err := store.GetRole(ctx, s, store.RoleResponder); err != nil {
		return "", upstream(err)
	}
	now, h := db.Now(), persona.Hash(embedded)
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, seedPersonaSQL, embedded, h, now, h, now)
		return err
	}); err != nil {
		return "", upstream(err)
	}
	row, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		return "", upstream(err)
	}
	if row.PersonaText != nil && *row.PersonaText != "" {
		return *row.PersonaText, nil
	}
	return embedded, nil
}

func DeployResponderFiles(ctx context.Context, fsys ports.LocalFS, dir string, port int, dataDir, botID string, managerID *string, personaText string, cli []byte) (Deployed, error) {
	if err := deployDir(dir); err != nil {
		return Deployed{}, err
	}
	if err := fsys.MkdirAll(ctx, filepath.Join(dir, "bin"), 0o755); err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(dir, "CLAUDE.md"), []byte(SharedAgentMD())); err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(dir, "persona.md"), []byte(personaText)); err != nil {
		return Deployed{}, err
	}
	rt, err := serdejson.MarshalPrettySorted(RuntimeJSON(port, botID, managerID, dataDir))
	if err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(dir, "runtime.json"), rt); err != nil {
		return Deployed{}, err
	}
	if _, err := fsys.Stat(ctx, filepath.Join(dir, "handoff.md")); err != nil {
		if err := writeAtomic(ctx, fsys, filepath.Join(dir, "handoff.md"), []byte(responderHandoff)); err != nil {
			return Deployed{}, err
		}
	}
	if err := fsys.WriteFileAtomic(ctx, filepath.Join(dir, "bin", "agm"), cli, 0o755); err != nil {
		return Deployed{}, err
	}
	return Deployed{Cwd: dir, AgmCLI: "deployed"}, nil
}

const setCwdSQL = "UPDATE bots SET cwd=? WHERE id=?"

func EnsureEnv(ctx context.Context, d EnvDeps, req EnvRequest) (EnvResult, error) {
	if unwired(d.Store, d.FS, d.Projector, d.Emit) || d.DataDir == "" || d.PersonaDoc == "" || len(d.CLI) == 0 {
		return EnvResult{}, ErrUnwired
	}
	s := d.Store
	row, err := store.GetRole(ctx, s, store.RoleResponder)
	if err != nil {
		return EnvResult{}, upstream(err)
	}
	identity := orStored(req.Identity, row.Identity)
	model := runaux.CanonicalModel("claude", orStored(req.Model, row.Model))
	effort := orStored(req.Effort, row.Effort)
	if !ValidModel(model) {
		return EnvResult{}, bad("model must look like a CLI alias ([a-z0-9][a-z0-9._-]{0,39}), got \"" + model + "\"")
	}
	effort, err = config.NormalizeEffort("claude", effort)
	if err != nil {
		return EnvResult{}, bad(err.Error())
	}
	if effort == "" {
		return EnvResult{}, bad("effort must not be empty")
	}
	if release := identityfence.Admit("local", "claude", &identity); release != nil {
		defer release()
	}
	if !d.Projector.IdentityConfigured(ctx, "local", identity) {
		return EnvResult{}, ports.NewLcConflict("responder identity is not configured on this host", map[string]any{"reason": "identity_missing", "identity": identity})
	}
	dir := Dir(d.DataDir)
	if err := d.FS.MkdirAll(ctx, dir, 0o755); err != nil {
		return EnvResult{}, bad(dir + ": " + err.Error())
	}
	path, err := d.Projector.CanonicalPath(dir)
	if err != nil {
		return EnvResult{}, bad(err.Error())
	}
	personaText, err := EffectivePersona(ctx, s, PersonaBody(d.PersonaDoc))
	if err != nil {
		return EnvResult{}, err
	}
	var adopted *string
	if row.BotID != nil {
		if adopted, err = adoptIntoManagerProject(ctx, d, *row.BotID); err != nil {
			return EnvResult{}, err
		}
	}
	manager, err := store.GetOrInit(ctx, s)
	if err != nil {
		return EnvResult{}, upstream(err)
	}
	known := adopted
	if known == nil {
		known = row.ProjectID
	}
	projectID, botID, err := d.Projector.EnsureRoleBot(ctx, RoleBotPick{
		ProjectIDs: []*string{manager.ProjectID, known}, KnownBot: row.BotID, Mark: RoleSetupMark,
		FreshProject: db.NewULID(), FreshBot: db.NewULID(), Path: path, BotName: BotName,
		Identity: identity, Model: model, Effort: effort, Persona: personaText,
	})
	if errors.Is(err, ErrNameTaken) {
		return EnvResult{}, ports.NewLcConflict("a different bot is already called AGM-responder in the responder project", map[string]any{"reason": "name_taken", "name": BotName})
	}
	if err != nil {
		return EnvResult{}, upstream(err)
	}
	if err := setCwd(ctx, s, botID, path); err != nil {
		return EnvResult{}, err
	}
	deployed, err := DeployResponderFiles(ctx, d.FS, dir, d.Port, d.DataDir, botID, manager.BotID, personaText, d.CLI)
	if err != nil {
		return EnvResult{}, upstream(err)
	}
	if manager.BotID != nil {
		patrol := DeployInput{Dir: filepath.Join(d.DataDir, "supervisor", patrolBotName), Port: d.Port, DataDir: d.DataDir, BotID: *manager.BotID, ResponderID: &botID}
		if err := WriteRuntimeJSON(ctx, d.FS, patrol); err != nil {
			slog.Warn("could not record the responder in the patrol runtime.json", "error", err)
		}
	}
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, botID, projectID, deployed.Cwd); err != nil {
		return EnvResult{}, upstream(err)
	}
	if err := store.SetRoleRuntime(ctx, s, store.RoleResponder, identity, model, effort); err != nil {
		return EnvResult{}, upstream(err)
	}
	return EnvResult{ProjectID: projectID, BotID: botID, Deployed: deployed}, nil
}

func setCwd(ctx context.Context, s *db.CoreStore, botID, cwd string) error {
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, setCwdSQL, cwd, botID)
		return err
	}); err != nil {
		return upstream(err)
	}
	return nil
}

func MergeIntoManagerProject(ctx context.Context, d EnvDeps) (*string, error) {
	if unwired(d.Store, d.Projector, d.Emit) || d.DataDir == "" {
		return nil, ErrUnwired
	}
	row, err := store.GetRole(ctx, d.Store, store.RoleResponder)
	if err != nil {
		return nil, upstream(err)
	}
	if row.BotID == nil {
		return nil, nil
	}
	return adoptIntoManagerProject(ctx, d, *row.BotID)
}

func adoptIntoManagerProject(ctx context.Context, d EnvDeps, botID string) (*string, error) {
	sup, err := store.GetOrInit(ctx, d.Store)
	if err != nil {
		return nil, upstream(err)
	}
	if sup.ProjectID == nil {
		return nil, nil
	}
	manager := *sup.ProjectID
	dir := Dir(d.DataDir)
	cwd, err := d.Projector.CanonicalPath(dir)
	if err != nil {
		cwd = dir
	}
	moved, err := d.Projector.MoveBotToProject(ctx, botID, manager, cwd)
	if errors.Is(err, ErrBotMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, upstream(err)
	}
	if err := setCwd(ctx, d.Store, botID, cwd); err != nil {
		return nil, err
	}
	if err := store.SetRoleEnv(ctx, d.Store, store.RoleResponder, botID, manager, cwd); err != nil {
		return nil, upstream(err)
	}
	if moved {
		slog.Info("AGM 協調者併回巡檢的專案（工作目錄仍然分開）", "bot", botID, "project", manager, "cwd", cwd)
		d.Emit("bot_changed", map[string]any{"bot_id": botID})
	}
	return &manager, nil
}
