package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

func wireLifecycleRunStart(c *core, run *runwire.Run) error {
	peers := c.lcRun.peers
	identities := runwire.HostIdentities{
		Files: c.rt.LocalFS, Auth: run.Base.Auth, Cache: c.hosts.tools,
		Lookup: c.hosts.identities.IdentityForHost,
		Detect: func(ctx context.Context, host string, fence ports.HostFence) error {
			_, err := tools.Detect(ctx, c.hosts.recheck.Deps, host, fence)
			return err
		},
		Recheck: c.hosts.recheck.Recheck,
	}
	trusted, err := trust.New(trust.Deps{
		Files: c.rt.LocalFS, Exec: c.rt.HostExec, Auth: run.Base.Auth, LocalHome: identities.LocalHome, Now: c.rt.Clock.Now,
		IdentityEnv: func(ctx context.Context, host, name string) map[string]string {
			if id := identities.ForHost(ctx, host, name); id != nil {
				return id.Env
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	copies, err := agycopy.New(agycopy.Deps{
		Store: c.store, Exec: c.rt.HostExec, Hosts: scheduleAgyHosts{c.hosts.authority}, Identities: identities,
	})
	if err != nil {
		return err
	}
	forks := runwire.ConfigForks{Config: c.hosts.cfg.Get}
	flags := runwire.ConfigFlags{Config: c.hosts.cfg.Get}
	var transcripts start.Transcripts = runwire.StagedTranscripts{Store: c.store, Allow: c.transcriptWriteAllowed}
	if c.rt.Mode != ports.ModeLive {
		transcripts = shadowStartTranscripts{Transcripts: transcripts, refuse: c.outbound.guard}
	}
	preflight := runwire.LaunchPreflight{Run: run, Trust: trusted, HostIdentities: c.lcRun.launcher.Identities}
	effects := runwire.LaunchEffects{
		Store: c.store,
		ResumeMenu: func(ctx context.Context, kind, runID string, reported herdr.AgentStatus, expected *ports.HostFence) herdr.AgentStatus {
			return c.lcSend.send.Resume.AfterStart(ctx, kind, runID, reported, expected)
		},
		LiveStartFresh: c.ClaudeLiveStartFresh,
		BootVersionRead: func(ctx context.Context, fence *ports.HostFence, kind, botID, runID, paneID string) {
			c.lcSend.send.SpawnBootVersionRead(ctx, fence, kind, botID, runID, paneID)
		},
		NoticeCapture: func() func(string, string) { return peers.ScheduleCodexNoticeCapture },
		AgyCopies:     copies,
	}
	children := runwire.ChildOps{
		Run: run, Launcher: c.lcRun.launcher, Lifetime: c.lifetime,
		Adopted: func() runwire.AdoptedCapture {
			in := runwire.AdoptedCapture{CaptureHookless: c.lcRun.captureHookless}
			if turns := c.events.in.ExternalTurns; turns != nil {
				in.BeginExternalTurn = func(ctx context.Context, r db.Run) error { turns.Begin(ctx, r); return nil }
			}
			return in
		},
	}
	sends := runwire.StartingSends{
		Store: c.store,
		Ingest: func() func(context.Context, start.Relay, ports.BotID, string, string, string) {
			if c.projects.ingest == nil {
				return nil
			}
			return c.projects.ingest.IngestStartPrompt
		},
		AgyImages: func() func(context.Context, ports.BotID, ports.TurnID, string) error {
			return c.lcSend.peers.AgyImagesBegin
		},
		Wake: func() func(context.Context, ports.BotLockGuard, string) (bool, error) {
			if c.sup.w == nil {
				return nil
			}
			return c.sup.w.Sleep.WakeLocked
		},
	}

	peers.MainSession = func() string { return c.hosts.sessions.LocalSession }
	peers.StartHerdr = run.Base.HerdrAt
	peers.StartForkSources = func() start.ForkSources { return forks }
	peers.StartNamingPolicy = func() start.NamingPolicy { return runwire.AgentNaming{} }
	peers.StartIdentities = func() start.Identities { return identities }
	peers.StartFlags = func() start.Flags { return flags }
	peers.StartTranscripts = func() start.Transcripts { return transcripts }
	peers.StartEffects = func() start.Effects { return effects }
	peers.StartChildOps = func() start.ChildOps { return children }
	peers.StartChildSafety = func() start.ChildSafety { return reconcile.ChildSafety{Store: c.store} }
	peers.StartSends = func() start.Sends { return sends }
	peers.StartPreflight = func() start.Preflight { return preflight }
	return nil
}

const shadowAnchorWrite = "寫入對話倒回錨點"

type shadowStartTranscripts struct {
	start.Transcripts
	refuse func(string) error
}

func (t shadowStartTranscripts) RewindAnchor(context.Context, string) {
	_ = t.refuse(shadowAnchorWrite)
}

func (c *core) transcriptWriteAllowed(path string) error {
	if c.rt.Mode == ports.ModeLive {
		return nil
	}
	root, err := filepath.EvalSymlinks(c.shadowRoot)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		return c.outbound.guard("寫入非絕對路徑的對話檔 " + path)
	}
	rest := ""
	for probe := filepath.Clean(path); ; probe = filepath.Dir(probe) {
		real, err := filepath.EvalSymlinks(probe)
		if err == nil {
			if target := filepath.Join(real, rest); target != root && within(target, root) {
				return nil
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || probe == filepath.Dir(probe) {
			return err
		}
		if _, err := os.Lstat(probe); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		rest = filepath.Join(filepath.Base(probe), rest)
	}
	return c.outbound.guard("寫入 shadow 目錄外的對話檔 " + path)
}
