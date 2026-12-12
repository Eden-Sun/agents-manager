package supwire

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrolsetup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const StepStripRemoteControl = "supervisor strip remote control args"

type BotLifecycle interface {
	StartBot(ctx context.Context, botID string) error
	StopBot(ctx context.Context, botID string) error
	PromptControlPlane(ctx context.Context, botID, text, requestID, sender string) error
}

type SetupPorts struct {
	Config       responder.ConfigUpdater
	Read         func() (config.Config, error)
	Shell        func(host string) ([]tools.Identity, bool)
	Lifecycle    func() BotLifecycle
	ResponderDoc string
	Port         int
}

func setupUnwired(name string) error {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: unwired(name).Error(), Cause: ErrUnwired, Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": name, "retryable": false,
	}}
}

func setupErr(err error) error {
	if err == nil {
		return nil
	}
	var lc *ports.LcError
	switch {
	case errors.As(err, &lc):
		return lc
	case errors.Is(err, patrolsetup.ErrUnwired):
		return setupUnwired("supervisor setup")
	case errors.Is(err, responder.ErrUnwired):
		return setupUnwired("responder")
	}
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func deployedJSON(d responder.Deployed) map[string]any {
	return map[string]any{"cwd": d.Cwd, "agm_cli": d.AgmCLI}
}

func (w *Wiring) configEnv() responder.ConfigEnv {
	return responder.ConfigEnv{Config: w.cfg.Setup.Config, Read: w.cfg.Setup.Read, Shell: w.cfg.Setup.Shell}
}

func (w *Wiring) patrolDeps() patrolsetup.Deps {
	return patrolsetup.Deps{
		Store: w.cfg.Store, FS: w.cfg.FS, Env: w.configEnv(), Emit: w.cfg.Emit, DataDir: w.cfg.DataDir,
		Port: w.cfg.Setup.Port, PersonaDoc: w.cfg.PersonaDoc, CLI: []byte(w.cfg.EmbeddedCLI),
	}
}

func (w *Wiring) ResponderDeps() responder.Deps {
	return responder.Deps{
		Store: w.cfg.Store, Clock: w.cfg.Clock, Deadlines: w.responderDeadlines, Lock: w.Locker, Emit: w.cfg.Emit,
		Lifecycle: responderLifecycle{w: w}, Quota: w.responderQuota(), Prompter: w.responderPrompter(), Login: w.responderLogin(),
		Config: w.cfg.ResponderNotify, Faults: w.Faults.Reason,
	}
}

func (w *Wiring) SetupRecover() []Step {
	return []Step{{Order: OrderSupervisor, Name: StepStripRemoteControl, Run: func(ctx context.Context) error {
		n, err := patrolsetup.StripRemoteControlArgs(ctx, w.patrolDeps())
		switch {
		case err != nil:
			slog.Warn("could not remove --remote-control from supervisor bot args", "error", err)
		case n > 0:
			slog.Info("removed --remote-control from supervisor bot args; restart them to apply", "n", n)
		}
		return nil
	}}}
}

type responderLifecycle struct{ w *Wiring }

var _ responder.Lifecycle = responderLifecycle{}

func (l responderLifecycle) bots() (BotLifecycle, error) {
	if get := l.w.cfg.Setup.Lifecycle; get != nil {
		if v := get(); v != nil {
			return v, nil
		}
	}
	return nil, setupUnwired("responder lifecycle")
}

func (l responderLifecycle) StartBot(ctx context.Context, botID string) error {
	b, err := l.bots()
	if err != nil {
		return err
	}
	return b.StartBot(ctx, botID)
}

func (l responderLifecycle) StopBot(ctx context.Context, botID string) error {
	b, err := l.bots()
	if err != nil {
		return err
	}
	return b.StopBot(ctx, botID)
}

func (l responderLifecycle) PromptControlPlane(ctx context.Context, botID, text, requestID, sender string) error {
	b, err := l.bots()
	if err != nil {
		return err
	}
	return b.PromptControlPlane(ctx, botID, text, requestID, sender)
}

func (l responderLifecycle) SpawnController(generation int64) { l.w.Loop.Spawn(generation) }

type ResponderAPI struct{ w *Wiring }

var _ supapi.Responder = ResponderAPI{}

func (a ResponderAPI) EnsureEnv(ctx context.Context, identity, model, effort *string) (string, any, error) {
	cfg := a.w.cfg
	if cfg.Setup.Config == nil || cfg.Setup.Read == nil {
		return "", nil, setupUnwired("responder setup")
	}
	out, err := responder.EnsureEnv(ctx, responder.EnvDeps{
		Store: cfg.Store, FS: cfg.FS, Projector: a.w.configEnv(), Emit: cfg.Emit, DataDir: cfg.DataDir,
		Port: cfg.Setup.Port, PersonaDoc: cfg.Setup.ResponderDoc, CLI: []byte(cfg.EmbeddedCLI),
	}, responder.EnvRequest{Identity: identity, Model: model, Effort: effort})
	if err != nil {
		return "", nil, setupErr(err)
	}
	return out.BotID, deployedJSON(out.Deployed), nil
}

func (a ResponderAPI) StartRequested(ctx context.Context) error {
	return setupErr(responder.StartRequested(ctx, a.w.ResponderDeps()))
}

func (a ResponderAPI) Stop(ctx context.Context) error {
	return setupErr(responder.Stop(ctx, a.w.ResponderDeps()))
}

func (a ResponderAPI) StatusJSON(ctx context.Context) (map[string]any, error) {
	out, err := responder.StatusJSON(ctx, a.w.ResponderDeps())
	return out, setupErr(err)
}

func (a ResponderAPI) PersonaBody() string {
	return responder.PersonaBody(a.w.cfg.Setup.ResponderDoc)
}

func (a ResponderAPI) EffectivePersona(ctx context.Context) (string, error) {
	if a.w.cfg.Setup.ResponderDoc == "" {
		return "", setupUnwired("responder persona")
	}
	text, err := responder.EffectivePersona(ctx, a.w.cfg.Store, a.PersonaBody())
	return text, setupErr(err)
}

func (a ResponderAPI) SetPersona(ctx context.Context, text string, expected *int64) (int64, error) {
	version, err := responder.SetPersona(ctx, a.w.cfg.Store, text, expected)
	return version, setupErr(err)
}

func (a ResponderAPI) ApplyPersona(ctx context.Context, text string) error {
	cfg := a.w.cfg
	return setupErr(responder.ApplyPersona(ctx, responder.PersonaDeps{
		Store: cfg.Store, FS: cfg.FS, Config: cfg.Setup.Config, DataDir: cfg.DataDir,
	}, text))
}

type CLIAPI struct{ w *Wiring }

var _ supapi.CLI = CLIAPI{}

func (c CLIAPI) dirs(ctx context.Context) []maint.RoleDir {
	return maint.ConfiguredRoleDirs(ctx, c.w.cfg.Store, maint.DefaultDirs{
		Patrol: patrolsetup.Dir(c.w.cfg.DataDir), Responder: responder.Dir(c.w.cfg.DataDir),
	})
}

func (c CLIAPI) Status(ctx context.Context) map[string]any {
	st := maint.Status(ctx, c.w.cfg.FS, c.dirs(ctx), c.w.cfg.EmbeddedCLI)
	roles := make([]map[string]any, 0, len(st.Roles))
	for _, r := range st.Roles {
		var installed any
		if r.InstalledHash != nil {
			installed = *r.InstalledHash
		}
		roles = append(roles, map[string]any{
			"role": r.Role, "dir": r.Dir, "path": r.Path, "installed_hash": installed, "state": r.State,
		})
	}
	return map[string]any{"embedded_hash": st.EmbeddedHash, "roles": roles}
}

func (c CLIAPI) Refresh(ctx context.Context) []map[string]any {
	outcomes := maint.RefreshWith(ctx, c.w.cfg.Store, c.w.cfg.FS, c.dirs(ctx), c.w.cfg.EmbeddedCLI)
	out := make([]map[string]any, 0, len(outcomes))
	for _, r := range outcomes {
		row := map[string]any{"role": r.Role, "outcome": r.Outcome}
		if r.Outcome == "failed" {
			row["error"] = r.Error
		}
		out = append(out, row)
	}
	return out
}
