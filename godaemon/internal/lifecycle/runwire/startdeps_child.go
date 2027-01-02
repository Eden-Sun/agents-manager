package runwire

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type AdoptedCapture struct {
	BeginExternalTurn func(ctx context.Context, run db.Run) error
	CaptureHookless   func(ctx context.Context, runID ports.RunID, bot ports.BotID, seed bool) error
}

type ChildOps struct {
	Run      *Run
	Launcher *LauncherSources
	Adopted  func() AdoptedCapture
	Lifetime func() context.Context
}

var _ start.ChildOps = ChildOps{}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func fetchRow[T db.Record](ctx context.Context, store *db.CoreStore, id string) (*T, error) {
	var out *T
	err := store.Read(func(q db.CoreConn) (err error) {
		out, err = db.Fetch[T](ctx, q, id)
		return err
	})
	return out, err
}

func (b *Base) botHost(ctx context.Context, bot ports.BotID) (string, error) {
	var host string
	err := b.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	if err != nil {
		return "", upstream(err)
	}
	return host, nil
}

func (b *Base) fenceHolds(ctx context.Context, bot ports.BotID, fence ports.HostFence) (bool, error) {
	host, err := b.botHost(ctx, bot)
	if err != nil {
		return false, err
	}
	if host != fence.HostID {
		return false, nil
	}
	current, err := b.Auth.IsCurrent(ctx, fence)
	if err != nil {
		return false, upstream(err)
	}
	return current, nil
}

func (c ChildOps) ClientForRun(ctx context.Context, run db.Run) (start.HerdrClient, *ports.HostFence, error) {
	b := c.Run.Base
	if err := b.refuseHandedOff(ctx, run.BotID); err != nil {
		return nil, nil, err
	}
	host, err := b.botHost(ctx, run.BotID)
	if err != nil {
		return nil, nil, err
	}
	noClient := &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("no Herdr session is available for run `%s`", run.ID)}
	fence, err := b.Auth.Fence(ctx, host)
	if err != nil {
		return nil, nil, upstream(err)
	}
	if fence == nil {
		return nil, nil, noClient
	}
	changed := ports.NewLcConflict("host_changed", map[string]any{"run_id": run.ID, "retryable": true, "sent": false})
	if ok, err := b.fenceHolds(ctx, run.BotID, *fence); err != nil {
		return nil, nil, err
	} else if !ok {
		return nil, nil, changed
	}
	var session ports.SessionID
	if run.HerdrSession != nil && *run.HerdrSession != "" {
		session = *run.HerdrSession
	} else {
		bot, err := fetchRow[db.Bot](ctx, b.Store, run.BotID)
		if err != nil {
			return nil, nil, upstream(err)
		}
		if bot == nil {
			return nil, nil, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
		}
		s, ok := StartRoutes{B: b}.SessionForBot(ctx, *bot, host, fence)
		if !ok {
			return nil, nil, changed
		}
		session = s
	}
	client, found := StartRoutes{B: b}.Herdr(ctx, host, session, fence)
	holds, err := b.fenceHolds(ctx, run.BotID, *fence)
	switch {
	case err != nil:
		return nil, nil, err
	case !holds:
		return nil, nil, changed
	case !found:
		return nil, nil, noClient
	}
	return client, fence, nil
}

func sessionID(a herdr.AgentInfo) string {
	if s := lcaux.HerdrSessionID(a); s != nil {
		return *s
	}
	return ""
}

func runIdentity(run db.Run) ports.PaneIdentity {
	return ports.PaneIdentity{PaneID: trimmed(run.PaneID), NativeSessionID: trimmed(run.NativeSessionID), TerminalID: trimmed(run.TerminalID), AgentName: trimmed(run.AgentName)}
}

func paneIdentityOf(a herdr.AgentInfo) ports.PaneIdentity {
	return ports.PaneIdentity{PaneID: a.PaneID, NativeSessionID: sessionID(a), TerminalID: trimmed(a.TerminalID), AgentName: trimmed(a.Name)}
}

func targetStale(client *fencedHerdr, run db.Run) bool {
	pane := trimmed(run.PaneID)
	ours := trimmed(run.NativeSessionID)
	if other, err := client.AgentGet(pane); err == nil && other != nil {
		return !ports.ProvenPaneOwnership(runIdentity(run), paneIdentityOf(*other), true)
	}
	if ours == "" {
		return false
	}
	agents, err := client.agentList()
	if err != nil {
		return false
	}
	identities := make([]ports.PaneIdentity, len(agents))
	for i, a := range agents {
		identities[i] = paneIdentityOf(a)
	}
	return ports.PaneSessionElsewhere(ours, pane, identities)
}

func (c ChildOps) ExecutionTarget(ctx context.Context, client start.HerdrClient, run db.Run, _ db.Bot) (string, error) {
	target := trimmed(run.PaneID)
	if target == "" {
		return "", &ports.LcError{Kind: ports.LcNotFound, Message: "pane"}
	}
	fenced, ok := client.(*fencedHerdr)
	if !ok {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: "cannot check the child pane: the herdr client does not list agents"}
	}
	bound, _ := fenced.Within(ctx).(*fencedHerdr)
	if targetStale(bound, run) {
		return "", ports.NewLcConflict("pane_reused", map[string]any{"run_id": run.ID, "pane_id": target, "sent": false})
	}
	return target, nil
}

func botArgs(bot db.Bot) []string {
	var out []string
	if err := serdejson.UnmarshalString(bot.ArgsJSON, &out); err != nil {
		return nil
	}
	return claudechrome.Strip(out)
}

func (c ChildOps) ChildArgs(ctx context.Context, bot db.Bot, host string) ([]string, error) {
	model := ""
	if bot.Model != nil {
		model = *bot.Model
	}
	args := setup.PermissionArgs(bot.Kind, bot.AutoApprove != 0, muse.IsAPIModel(model))
	extras := launcherExtras{r: c.Run, src: c.Launcher}
	overlay, err := extras.OverlayFor(ctx, bot)
	if err != nil {
		return nil, upstream(err)
	}
	deps := start.SetupLauncherDeps{Deps: c.Run.Setup, Extras: extras}
	launched := c.Run.Start.LaunchModelBot(ctx, deps, deps, bot, host)
	if overlay.Model != nil {
		launched.Model = overlay.Model
	}
	args = append(args, setup.ModelArgs(launched)...)
	args = append(args, botArgs(bot)...)
	return ownServerArgs(bot.Kind, append(args, overlay.Args...)), nil
}

func ownServerArgs(kind string, args []string) []string {
	if kind != "agy" || slices.Contains(args, "--no-server") {
		return args
	}
	return append(args, "--no-server")
}

func (c ChildOps) SpawnAdoptedCapture(runID ports.RunID, botID ports.BotID) {
	b := c.Run.Base
	b.RT.BgTasks.Go(c.Lifetime(), "adopted-capture", func(ctx context.Context) {
		if err := b.RT.Clock.Sleep(ctx, poller.AdoptedCaptureDelay); err != nil {
			return
		}
		run, err := fetchRow[db.Run](ctx, b.Store, runID)
		if err != nil || run == nil {
			return
		}
		bot, err := fetchRow[db.Bot](ctx, b.Store, botID)
		if err != nil || bot == nil || !poller.IsHookless(bot, run) {
			return
		}
		var in AdoptedCapture
		if c.Adopted != nil {
			in = c.Adopted()
		}
		if run.AgentStatus == "working" {
			err = ErrNotWired
			if in.BeginExternalTurn != nil {
				err = in.BeginExternalTurn(ctx, *run)
			}
			if err != nil {
				slog.Warn("adopted pane: external turn not opened", "run", runID, "bot", botID, "error", err)
			}
			return
		}
		if in.CaptureHookless == nil {
			slog.Warn("adopted pane: hookless capture is not wired", "run", runID, "bot", botID)
			return
		}
		if err := in.CaptureHookless(ctx, runID, botID, true); err != nil {
			slog.Debug("adopted pane capture failed", "run", runID, "error", err)
		}
	})
}
