package paneidentity

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	managedChild        = "child"
	sqlStampRunIdentity = `UPDATE runs SET runtime_identity = ?
          WHERE bot_id = ? AND pane_id = ? AND state IN ('starting','running','stopping') AND runtime_identity IS NULL`
	sqlSetBotIdentity = "UPDATE bots SET identity = ? WHERE id = ? AND managed_by = 'child'"
)

var ErrNotReady = errors.New("pane identity dependencies are incomplete")

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type ProcEnv interface {
	EnvOf(ctx context.Context, host string, pid int64) (map[string]string, bool)
}

type Identities interface {
	IdentitiesForHost(ctx context.Context, host string) []config.IdentityCfg
}

type Admitter interface {
	Admit(ctx context.Context, host, kind, identity string) (release func(), admitted bool)
}

type Events interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type BotStatus interface {
	EmitBotStatus(ctx context.Context, botID string)
}

type Deps struct {
	Store      *db.CoreStore
	Hosts      Hosts
	ProcEnv    ProcEnv
	Identities Identities
	Admit      Admitter
	Events     Events
	Status     BotStatus
	Probes     *Probes
}

type Service struct {
	deps Deps
}

func New(deps Deps) (*Service, error) {
	if deps.Store == nil || deps.Hosts == nil || deps.ProcEnv == nil || deps.Identities == nil || deps.Admit == nil ||
		deps.Events == nil || deps.Status == nil || deps.Probes == nil {
		return nil, ErrNotReady
	}
	return &Service{deps: deps}, nil
}

func (s *Service) ProbeDue(host, botID, paneID string) bool {
	return s.deps.Probes.Due(host, botID, paneID)
}

func (s *Service) ResetProbe(host, botID, paneID string) {
	s.deps.Probes.Reset(host, botID, paneID)
}

type PsProcEnv struct {
	Hosts Hosts
	Exec  ports.HostExecPort
}

func (p PsProcEnv) EnvOf(ctx context.Context, host string, pid int64) (map[string]string, bool) {
	fence, err := p.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil, false
	}
	res, err := p.Exec.Exec(ctx, *fence, PsCmd(pid), nil)
	if err != nil || res.ExitCode != 0 {
		return nil, false
	}
	env := ParsePsEnv(res.Stdout)
	return env, len(env) > 0
}

func identityKnown(list []config.IdentityCfg, name string) bool {
	for _, i := range list {
		if i.Name == name {
			return true
		}
	}
	return strings.TrimSpace(name) == "agy"
}

func (s *Service) SyncChildIdentity(ctx context.Context, host string, bot db.Bot, paneID string, pid *int64) {
	if bot.ManagedBy != managedChild {
		return
	}
	varName, ok := quota.ConfigDirVar(bot.Kind)
	if !ok || pid == nil || *pid <= 0 {
		return
	}
	probes := s.deps.Probes
	if !probes.Due(host, bot.ID, paneID) {
		return
	}
	token, ok := probes.Begin(host, bot.ID, paneID)
	if !ok {
		return
	}
	completed := false
	defer func() {
		if !completed {
			probes.Release(host, bot.ID, paneID, token)
		}
	}()
	fence, err := s.deps.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		slog.Debug("host disappeared before child identity detection", "host", host, "bot", bot.Name)
		return
	}
	home, err := s.deps.Hosts.Home(ctx, *fence)
	if err != nil {
		slog.Warn("child identity detection deferred because the host HOME is unreadable", "host", host, "bot", bot.Name, "error", err)
		return
	}
	if !s.current(ctx, *fence) {
		return
	}
	env, ok := s.deps.ProcEnv.EnvOf(ctx, host, *pid)
	if !ok {
		slog.Debug("cannot read the child pane's environment", "host", host, "bot", bot.Name, "pid", *pid)
		return
	}
	identities := s.deps.Identities.IdentitiesForHost(ctx, host)
	known := false
	for _, i := range identities {
		known = known || i.Kind == bot.Kind
	}
	if !known {
		slog.Debug("no identities known for this kind yet; re-checking next pass", "host", host, "bot", bot.Name)
		return
	}
	var dir *string
	if d, ok := env[varName]; ok {
		dir = &d
	}
	name, ok := ChildIdentity(identities, bot.Kind, varName, home, dir)
	if !ok {
		completed = probes.Mark(host, bot.ID, paneID, token)
		slog.Debug("no identity owns the child's account; keeping the inherited identity", "host", host, "bot", bot.Name, "has_dir", dir != nil)
		return
	}
	same := name == "" || (bot.Identity != nil && *bot.Identity == name)
	persisted := false
	ran, err := s.deps.Hosts.RunIfCurrent(ctx, *fence, func(ctx context.Context) error {
		persisted = s.persist(ctx, host, bot, paneID, name, same)
		return nil
	})
	if err != nil || !ran || !persisted {
		return
	}
	completed = probes.Mark(host, bot.ID, paneID, token)
	if same {
		return
	}
	slog.Info("reconcile: the child is on its own account, not the one it was adopted with", "host", host, "bot", bot.Name, "pane", paneID,
		"was", bot.Identity, "now", name)
	if err := s.deps.Events.Emit(ctx, "bot_changed", map[string]any{"bot_id": bot.ID}); err != nil {
		slog.Warn("child identity recorded but bot_changed could not be emitted", "bot", bot.Name, "error", err)
	}
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := s.deps.Hosts.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (s *Service) persist(ctx context.Context, host string, bot db.Bot, paneID, name string, same bool) bool {
	release, admitted := s.deps.Admit.Admit(ctx, host, bot.Kind, name)
	if release != nil {
		defer release()
	}
	if admitted && !identityKnown(s.deps.Identities.IdentitiesForHost(ctx, host), name) {
		return false
	}
	if !s.stampRunIdentity(ctx, bot, paneID, name) {
		return false
	}
	if same {
		return true
	}
	if err := s.deps.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlSetBotIdentity, name, bot.ID)
		return err
	}); err != nil {
		slog.Warn("cannot record the account a child agent is running on", "bot", bot.Name, "error", err)
		return false
	}
	return true
}

func (s *Service) stampRunIdentity(ctx context.Context, bot db.Bot, paneID, name string) bool {
	var stamped int64
	if err := s.deps.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlStampRunIdentity, name, bot.ID, paneID)
		if err != nil {
			return err
		}
		stamped, err = res.RowsAffected()
		return err
	}); err != nil {
		slog.Warn("cannot record the account on the child's run", "bot", bot.Name, "error", err)
		return false
	}
	if stamped > 0 {
		s.deps.Status.EmitBotStatus(ctx, bot.ID)
	}
	return true
}
