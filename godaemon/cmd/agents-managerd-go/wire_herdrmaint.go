package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	apiherdrmaint "github.com/Eden-Sun/agents-manager/godaemon/internal/api/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/herdrmaint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorowned"
)

const herdrMaintArmOrder = 205

type herdrMaintInputs struct {
	UpgradeRunning func(host string) bool
}

var pendingHerdrMaintInputs = map[string]string{
	"UpgradeRunning": "host（daemon/src/herdr_upgrade.rs）：那台主機的 herdr 升級進行中旗標，接上後 herdr recovery 的 Maintenance 就齊",
}

type herdrMaintWiring struct {
	svc *herdrmaint.Service
	in  herdrMaintInputs
}

type herdrRecoveryMaintenance struct {
	*herdrmaint.Service
	running func(host string) bool
}

func (m herdrRecoveryMaintenance) HerdrUpgradeRunning(host string) bool { return m.running(host) }

type retireDrafts struct{ c *core }

func (d retireDrafts) ClearKeys(ctx context.Context, keys []string) {
	drafts.ClearKeys(ctx, d.c.store, d.c.bus, keys)
}

type retirementGuard struct{ store *db.CoreStore }

func (g retirementGuard) RetirementBlock(ctx context.Context, botID string) (*string, error) {
	var reason *string
	err := g.store.Read(func(q db.CoreConn) error {
		var err error
		reason, err = reconcile.RetirementBlockOn(ctx, q, botID)
		return err
	})
	return reason, err
}

func (c *core) herdrMaintGuard() herdrmaint.Guard { return retirementGuard{c.store} }

func (c *core) retireOwned(ctx context.Context) (reconcile.RetireOwned, error) {
	var owned *supervisorowned.Owned
	err := c.store.Read(func(q db.CoreConn) error {
		var err error
		owned, err = supervisorowned.Load(ctx, q)
		return err
	})
	if err != nil {
		return nil, err
	}
	return owned, nil
}

func (c *core) herdrMaintRetirer() herdrmaint.Retirer {
	if c.rt.HostRuntime == nil || c.rt.HerdrPort == nil {
		return nil
	}
	retire, err := reconcile.NewChildRetire(reconcile.RetireDeps{
		Store:        c.store,
		Routes:       c.rt.HostRuntime,
		Herdr:        c.rt.HerdrPort,
		Owned:        c.retireOwned,
		Maintenance:  c.maint.svc,
		Drafts:       retireDrafts{c},
		Events:       c.bus,
		Clock:        c.rt.Clock,
		BootID:       c.state.BootID,
		AfterRetired: func() {},
	})
	if err != nil {
		return nil
	}
	return retire
}

func (c *core) herdrMaintDeferred() herdrmaint.Deferrer {
	if c.lcRun.peers == nil || c.lcRun.peers.Reconcile == nil {
		return nil
	}
	if runner := c.lcRun.peers.Reconcile(); runner != nil {
		return runner
	}
	return nil
}

func (c *core) herdrNotifyGaps() []string {
	if c.lcSend.send == nil {
		return []string{"prompt orchestrator"}
	}
	return c.lcSend.gaps()
}

func (c *core) herdrResumeGaps() []string {
	if c.lcRun.start == nil || c.lcRun.peers == nil || c.sup.w == nil {
		return []string{"start service"}
	}
	p := c.lcRun.peers
	var out []string
	for name, missing := range map[string]bool{
		"StartHerdr": p.StartHerdr == nil, "StartForkSources": p.StartForkSources == nil, "StartNamingPolicy": p.StartNamingPolicy == nil,
		"StartIdentities": p.StartIdentities == nil, "StartLauncher": p.StartLauncher == nil, "StartFlags": p.StartFlags == nil,
		"StartTranscripts": p.StartTranscripts == nil, "StartEffects": p.StartEffects == nil, "StartAPIBots": p.StartAPIBots == nil,
		"StartChildOps": p.StartChildOps == nil, "StartChildSafety": p.StartChildSafety == nil, "StartSends": p.StartSends == nil,
		"StartPreflight": p.StartPreflight == nil,
	} {
		if missing {
			out = append(out, "peers."+name)
		}
	}
	sort.Strings(out)
	return out
}

func (c *core) herdrNotify(ctx context.Context, bot, text, crid string) (ports.PromptOut, error) {
	from := responder.DaemonSender
	return c.lcSend.send.Orchestrator.PromptFromAPI(ctx, bot, text, crid, nil, prompt.DaemonNoticeRelay(&from), false, nil)
}

func (c *core) herdrResumeWake(ctx context.Context, bot, why string) (bool, error) {
	woke, err := c.sup.w.IdleSleepWake(ctx, ports.BotID(bot), why)
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUnavailable && strings.HasPrefix(lc.Message, supwire.ErrUnwired.Error()) {
		return false, fmt.Errorf("%w: %s", apiherdrmaint.ErrNotWired, lc.Message)
	}
	return woke, err
}

func (c *core) herdrResumeStart(ctx context.Context, bot string, opts ports.StartOpts) (string, error) {
	run, err := c.lcRun.start.StartBotWith(ctx, ports.BotID(bot), opts)
	return string(run), err
}

func wireHerdrMaint(c *core) error {
	svc, err := herdrmaint.New(herdrmaint.Deps{
		Store:    c.store,
		Clock:    c.rt.Clock,
		Spawner:  c.state.Background,
		Lifetime: c.lifetime(),
		Guard:    c.herdrMaintGuard,
		Retirer:  c.herdrMaintRetirer,
		Deferred: c.herdrMaintDeferred,
	})
	if err != nil {
		return err
	}
	c.maint.svc = svc
	if running := c.maint.in.UpgradeRunning; running != nil {
		c.events.recovery.Maintenance = herdrRecoveryMaintenance{svc, running}
	}
	c.recover = append(c.recover, step{order: herdrMaintArmOrder, name: "herdr maintenance arm_on_startup", run: func(ctx context.Context) error {
		svc.ArmOnStartup(ctx)
		return nil
	}})
	if err := apiherdrmaint.Configure(&apiherdrmaint.Runtime{
		Store:      c.store,
		Windows:    svc,
		WindowGaps: svc.Missing,
		NotifyGaps: c.herdrNotifyGaps,
		ResumeGaps: c.herdrResumeGaps,
		Notify:     c.herdrNotify,
		Wake:       c.herdrResumeWake,
		Start:      c.herdrResumeStart,
		Spawn:      func(name string, fn func(context.Context)) { c.state.Background.Go(c.lifetime(), name, fn) },
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, apiherdrmaint.Reset)
	return nil
}
