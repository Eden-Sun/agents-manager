package quota

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const AgyModelsPaneTimeout = 45 * time.Second

type ProbeClients interface {
	ports.ModeMarker
	ClientForFence(ctx context.Context, host string, fence ports.HostFence) (ProbePane, error)
	ProbeTag(ctx context.Context, host string) (string, bool)
}

type AgyProbes struct {
	Exec    ports.HostExecPort
	Fences  HostFences
	Clients ProbeClients
	Marked  MarkedPane
	Locks   ProbeLocks
}

var (
	_ KickProbes         = (*AgyProbes)(nil)
	_ runaux.AgyPanePort = (*AgyProbes)(nil)
)

func NewAgyProbes(exec ports.HostExecPort, fences HostFences, clients ProbeClients, marked MarkedPane, locks ProbeLocks) *AgyProbes {
	return &AgyProbes{Exec: exec, Fences: fences, Clients: clients, Marked: marked, Locks: locks}
}

func kickFail(pf *quotaagy.ProbeFail) error {
	if pf == nil {
		return nil
	}
	if pf.AuthRequired {
		return ProbeFail{Auth: true}
	}
	return ProbeFail{Reason: pf.Reason, Message: pf.Message}
}

func keyed(rows []quotaagy.Row) []KeyedQuota {
	out := make([]KeyedQuota, 0, len(rows))
	for _, r := range rows {
		out = append(out, KeyedQuota{Key: r.Key, Quota: r.Quota})
	}
	return out
}

func (p *AgyProbes) TaggedProbeLabel(ctx context.Context, host, base string) string {
	if tag, ok := p.Clients.ProbeTag(ctx, host); ok {
		return hosts.TaggedLabel(base, tag)
	}
	return base
}

type localRun struct {
	stdout, stderr string
	timedOut       bool
	ok             bool
}

func (p *AgyProbes) shLocalCapture(ctx context.Context, fence ports.HostFence, script string, timeout time.Duration) (localRun, error) {
	res, err := p.Exec.Exec(ports.WithExecBudget(ctx, timeout), fence, script, nil)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return localRun{stdout: res.Stdout, stderr: res.Stderr, timedOut: true}, nil
		}
		return localRun{}, err
	}
	return localRun{stdout: res.Stdout, stderr: res.Stderr, ok: res.ExitCode == 0}, nil
}

func (p *AgyProbes) paneRun(ctx context.Context, host string, fence ports.HostFence, cmd string, timeout time.Duration, early func(string) bool, what string) (MarkedRun[paneOut], *quotaagy.ProbeFail) {
	var zero MarkedRun[paneOut]
	client, err := p.Clients.ClientForFence(ctx, host, fence)
	if err != nil {
		return zero, quotaagy.Other("not_connected", err.Error())
	}
	home, err := p.Fences.Home(ctx, fence)
	if err != nil {
		return zero, quotaagy.Other("pane", err.Error())
	}
	if cur, err := p.Fences.IsCurrent(ctx, fence); err != nil || !cur {
		return zero, quotaagy.Other("superseded", fmt.Sprintf("host `%s` changed before its %s", host, what))
	}
	label := p.TaggedProbeLabel(ctx, host, quotaagy.ProbeLabelPrefix)
	run, err := RunMarkedPane(ctx, p.Marked, client, home, label, map[string]string{}, cmd, timeout, quotaagy.PaneBegin, paneDone, early)
	if err != nil {
		return zero, quotaagy.Other("pane", fmt.Sprintf("could not run the %s pane on %s: %v", what, host, err))
	}
	if cur, err := p.Fences.IsCurrent(ctx, fence); err != nil || !cur {
		return zero, quotaagy.Other("superseded", fmt.Sprintf("host `%s` was reconnected/reconfigured during the %s; stale result discarded", host, what))
	}
	return run, nil
}

type paneOut struct {
	rc   int
	text string
}

func paneDone(screen string) (paneOut, bool) {
	rc, text, ok := quotaagy.PaneDoneOut(screen)
	return paneOut{rc, text}, ok
}

func authEarly(screen string) bool { return quotaagy.AuthRequired(quotaagy.AfterBegin(screen)) }

func (p *AgyProbes) IdentityProbe(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg) ([]KeyedQuota, error) {
	env := identityEnv(idn, home)
	if fence.HostID == hosts.LocalHost {
		run, err := p.shLocalCapture(ctx, fence, quotaagy.ProbeScriptWithEnv(&exe, env), quotaagy.ProbeTimeout)
		if err != nil {
			return nil, kickFail(quotaagy.Other("timeout", err.Error()))
		}
		rows, pf := quotaagy.ReadLocalRun(host, run.timedOut, run.stdout, run.stderr, uint64(quotaagy.ProbeTimeout/time.Second))
		if pf != nil {
			return nil, kickFail(pf)
		}
		return keyed(rows), nil
	}
	rows, pf := p.PaneProbe(ctx, host, fence, exe, env)
	if pf != nil {
		return nil, kickFail(pf)
	}
	return keyed(rows), nil
}

func (p *AgyProbes) PaneProbe(ctx context.Context, host string, fence ports.HostFence, exe string, env map[string]string) ([]quotaagy.Row, *quotaagy.ProbeFail) {
	run, pf := p.paneRun(ctx, host, fence, quotaagy.PaneProbeCommandWithEnv(&exe, env), quotaagy.ProbeTimeout, authEarly, "agy quota probe")
	if pf != nil {
		return nil, pf
	}
	switch run.Kind {
	case MarkedDone:
		return quotaagy.ReadUsage(host, &run.Value.rc, run.Value.text)
	case MarkedEarly:
		return nil, quotaagy.AuthRequiredFail()
	case MarkedTimedOut:
	}
	return nil, quotaagy.ProbeTimeoutFailure(host, uint64(quotaagy.ProbeTimeout/time.Second), quotaagy.AfterBegin(run.Screen))
}

func (p *AgyProbes) LocalKick(ctx context.Context, exe string, env map[string]string, model *string) error {
	if p.Fences == nil {
		return kickFail(quotaagy.Other("fence_unavailable", "local host fence not wired"))
	}
	f, err := p.Fences.Fence(ctx, hosts.LocalHost)
	if err != nil {
		return kickFail(quotaagy.Other("fence_unavailable", "local host fence unavailable: "+err.Error()))
	}
	if f == nil {
		return kickFail(quotaagy.Other("fence_unavailable", "local host is not connected"))
	}
	run, err := p.shLocalCapture(ctx, *f, quotaagy.KickScriptWithEnv(&exe, env, model), KickTimeout)
	if err != nil {
		return kickFail(quotaagy.Other("timeout", err.Error()))
	}
	return kickFail(quotaagy.KickOutcome(run.timedOut, run.ok, run.stdout+run.stderr))
}

func (p *AgyProbes) PaneKick(ctx context.Context, host string, fence ports.HostFence, exe string, env map[string]string, model *string) error {
	run, pf := p.paneRun(ctx, host, fence, quotaagy.PaneKickCommand(&exe, env, model), KickTimeout, authEarly, "agy 7d kick-start")
	if pf != nil {
		return kickFail(pf)
	}
	switch run.Kind {
	case MarkedDone:
		return kickFail(quotaagy.KickOutcome(false, run.Value.rc == 0, run.Value.text))
	case MarkedEarly:
		return ProbeFail{Auth: true}
	case MarkedTimedOut:
	}
	return ProbeFail{Message: fmt.Sprintf("agy 7d kick-start on %s timed out", host)}
}

func (p *AgyProbes) AgyModelsOnPane(ctx context.Context, host, exe string, home *string) ([]runaux.Model, error) {
	unlock := p.Locks.Lock(host + kickProbeLockTail)
	defer unlock()
	fence, err := p.Fences.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil, fmt.Errorf("unknown host `%s`", host)
	}
	env := map[string]string{}
	if home != nil {
		env["HOME"] = *home
	}
	early := func(screen string) bool { return quotaagy.ModelsSignInRequired(quotaagy.AfterBegin(screen)) }
	run, pf := p.paneRun(ctx, host, *fence, quotaagy.PaneModelsCommand(&exe, env), AgyModelsPaneTimeout, early, "agy models probe")
	if pf != nil {
		return nil, errors.New(pf.Message)
	}
	switch run.Kind {
	case MarkedDone:
		return runaux.AgyModelsFromScreen(run.Value.text), nil
	case MarkedEarly:
		return []runaux.Model{}, nil
	case MarkedTimedOut:
	}
	return nil, fmt.Errorf("`agy models` on %s did not finish within %ds", host, int(AgyModelsPaneTimeout/time.Second))
}
