package miscwrites

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	probeBudget     = 8 * time.Second
	hookUnavailable = "unavailable"
)

type StopTarget struct {
	Host        string
	CodexHome   string
	Command     string
	KillGuardSH string
	RemoteRoot  string
}

type GuardState struct {
	Status                string
	PolicyChangeAvailable bool
}

type StopHookFiles interface {
	StopStatus(ctx context.Context, t StopTarget) (string, error)
	GuardStatus(ctx context.Context, t StopTarget, codexVersion string) (GuardState, error)
	RecordGuard(host, codexHome, status string)
	InstallAndTrust(ctx context.Context, t StopTarget, codexVersion string) error
	LockHome(ctx context.Context, host, codexHome string) (func(), error)
}

type StopHookHosts interface {
	StopHookConfig() (enabled bool, hosts []string, err error)
	CodexIdentities(ctx context.Context, host string) ([]tools.Identity, error)
	HomeOf(ctx context.Context, host string) (string, error)
	CodexVersion(ctx context.Context, host string) (string, error)
}

type StopHook struct {
	Files    StopHookFiles
	Hosts    StopHookHosts
	DataDir  string
	Instance string
}

type stopEntry struct {
	Host         string  `json:"host"`
	Identity     *string `json:"identity"`
	CodexHome    string  `json:"codex_home"`
	Status       string  `json:"status"`
	KillGuard    string  `json:"kill_guard"`
	PolicyChange bool    `json:"kill_guard_policy_change_available"`
}

type stopReport struct {
	Enabled bool        `json:"enabled"`
	Entries []stopEntry `json:"entries"`
}

type trustBody struct {
	Host     string  `json:"host"`
	Identity *string `json:"identity" serde:"default"`
}

func (s *StopHook) codexVersion(ctx context.Context, host string) string {
	ctx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	v, err := s.Hosts.CodexVersion(ctx, host)
	if err != nil {
		return ""
	}
	return v
}

func (s *StopHook) resolve(ctx context.Context, host string, identity *string) (StopTarget, error) {
	t := StopTarget{Host: host}
	envHome, hasEnv := "", false
	if identity != nil {
		ids, err := s.Hosts.CodexIdentities(ctx, host)
		if err != nil {
			return t, upstream(err)
		}
		id, ok := tools.IdentityForHost(ids, *identity)
		if !ok {
			return t, notFound("codex identity `" + *identity + "` on `" + host + "`")
		}
		envHome, hasEnv = id.Env["CODEX_HOME"]
	}
	home, err := s.Hosts.HomeOf(ctx, host)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) {
			return t, lc
		}
		return t, upstream(err)
	}
	t.CodexHome = strings.TrimRight(home, "/") + "/.codex"
	if hasEnv {
		t.CodexHome = config.ExpandHome(envHome, home)
	}
	if host == localHost {
		t.Command = clihooks.LocalStopCommand(s.DataDir)
		return t, nil
	}
	t.RemoteRoot = hosts.RemoteRootFor(s.Instance, s.Instance != "")
	t.Command = hosts.SHQuote(home + "/" + t.RemoteRoot + "/" + clihooks.CodexHookSH)
	t.KillGuardSH = home + "/" + t.RemoteRoot + "/" + killguard.RemoteSH
	return t, nil
}

func (s *StopHook) inspect(ctx context.Context, t StopTarget, identity *string, version string) stopEntry {
	e := stopEntry{Host: t.Host, Identity: identity, CodexHome: t.CodexHome, Status: hookUnavailable, KillGuard: hookUnavailable}
	probe, cancel := context.WithTimeout(ctx, probeBudget)
	if status, err := s.Files.StopStatus(probe, t); err == nil {
		e.Status = status
	}
	cancel()
	probe, cancel = context.WithTimeout(ctx, probeBudget)
	defer cancel()
	if guard, err := s.Files.GuardStatus(probe, t, version); err == nil {
		e.KillGuard, e.PolicyChange = guard.Status, guard.PolicyChangeAvailable
	}
	s.Files.RecordGuard(t.Host, t.CodexHome, e.KillGuard)
	return e
}

func stopHookReport(rt *Runtime, r *http.Request) (response, error) {
	s, ctx := rt.StopHook, r.Context()
	enabled, names, err := s.Hosts.StopHookConfig()
	if err != nil {
		return response{}, upstream(err)
	}
	out := stopReport{Enabled: enabled, Entries: []stopEntry{}}
	for _, host := range names {
		version := s.codexVersion(ctx, host)
		identities := []*string{nil}
		ids, err := s.Hosts.CodexIdentities(ctx, host)
		if err != nil {
			return response{}, upstream(err)
		}
		for _, id := range ids {
			identities = append(identities, &id.Name)
		}
		for _, identity := range identities {
			t, err := s.resolve(ctx, host, identity)
			if err != nil {
				out.Entries = append(out.Entries, stopEntry{Host: host, Identity: identity, Status: hookUnavailable, KillGuard: hookUnavailable})
				continue
			}
			out.Entries = append(out.Entries, s.inspect(ctx, t, identity, version))
		}
	}
	return response{status: http.StatusOK, body: out, asIs: true}, nil
}

func stopHookTrust(rt *Runtime, r *http.Request) (response, error) {
	var in trustBody
	if err := axumbody.Decode(r, &in); err != nil {
		return response{}, err
	}
	s, ctx := rt.StopHook, context.WithoutCancel(r.Context())
	_, names, err := s.Hosts.StopHookConfig()
	if err != nil {
		return response{}, upstream(err)
	}
	if !slices.Contains(names, in.Host) {
		return response{}, notFound("host `" + in.Host + "`")
	}
	t, err := s.resolve(ctx, in.Host, in.Identity)
	if err != nil {
		return response{}, err
	}
	unlock, err := s.Files.LockHome(r.Context(), t.Host, t.CodexHome)
	if err != nil {
		return response{}, upstream(err)
	}
	defer unlock()
	version := s.codexVersion(ctx, t.Host)
	if err := s.install(ctx, t, version); err != nil {
		return response{}, &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "stop_hook_not_trustable", "detail": err.Error()}}
	}
	return response{status: http.StatusOK, body: s.inspect(ctx, t, in.Identity, version), asIs: true}, nil
}

func (s *StopHook) install(ctx context.Context, t StopTarget, version string) error {
	if t.Host == localHost {
		return s.Files.InstallAndTrust(ctx, t, version)
	}
	ctx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()
	err := s.Files.InstallAndTrust(ctx, t, version)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("timed out")
	}
	return err
}
