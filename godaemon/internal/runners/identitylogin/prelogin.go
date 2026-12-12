package identitylogin

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

type PreloginDeps struct {
	InUse         func(ctx context.Context, host, kind string) bool
	Snapshot      func() []upstreamupdate.Status
	Install       upstreamupdate.LoginInstall
	NoteInstalled func(ctx context.Context, kind, host, version string)
	Lifetime      context.Context
}

type Prelogin struct {
	d    PreloginDeps
	jobs upstreamupdate.Prelogins
}

func NewPrelogin(d PreloginDeps) (*Prelogin, error) {
	if d.InUse == nil || d.Snapshot == nil || d.Install == nil || d.NoteInstalled == nil || d.Lifetime == nil {
		return nil, ErrNotReady
	}
	return &Prelogin{d: d}, nil
}

func (p *Prelogin) install(ctx context.Context, host, kind, target string) (*string, *upstreamupdate.LoginInstallError) {
	version, err := p.d.Install(ctx, host, kind, target)
	if err != nil {
		return nil, err
	}
	if version != nil {
		p.d.NoteInstalled(ctx, kind, host, *version)
	}
	return version, nil
}

func (p *Prelogin) Run(ctx context.Context, host, kind string) upstreamupdate.PreloginResult {
	supported := upstreamupdate.PreloginSupported(kind)
	inUse := !supported || p.d.InUse(ctx, host, kind)
	var status *upstreamupdate.Status
	for _, s := range p.d.Snapshot() {
		if s.Kind == kind {
			status = &s
			break
		}
	}
	plan := upstreamupdate.PlanPrelogin(supported, inUse, status, host, kind)
	if !plan.Install {
		return *plan.Done
	}
	return p.jobs.With(p.d.Lifetime, host, kind, plan.Target, plan.From, upstreamupdate.PreloginTimeout, p.install)
}
