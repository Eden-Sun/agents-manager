package observewire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type pendingTail struct{ h transcriptHost }

func NewPendingTailDeps(d TranscriptDeps) pendingquestion.RemoteDeps {
	return pendingTail{h: transcriptHost{d: d}}
}

func (p pendingTail) Run(ctx context.Context, id string) (*db.Run, error) { return p.h.run(ctx, id) }

func (p pendingTail) BotHost(ctx context.Context, botID string) (string, error) {
	return p.h.d.Roots.botHost(ctx, botID)
}

func (p pendingTail) Fence(ctx context.Context, host string) (*ports.HostFence, error) {
	return p.h.d.Clients.Hosts.Fence(ctx, host)
}

func (p pendingTail) IsCurrent(ctx context.Context, fence ports.HostFence) bool {
	ok, err := p.h.d.Clients.Hosts.RunIfCurrent(ctx, fence, func(context.Context) error { return nil })
	return err == nil && ok
}

func (p pendingTail) LiveSession(ctx context.Context, run db.Run) (string, bool) {
	return p.h.HerdrSession(ctx, transcriptRun(run))
}

func (p pendingTail) TailForSession(ctx context.Context, bot db.Bot, run db.Run, host, session string, max int64) (string, bool, error) {
	b, r := transcriptBot(bot), transcriptRun(run)
	site, ok, err := p.h.SiteFor(ctx, b, r)
	if err != nil || !ok || site.Host != host {
		return "", false, err
	}
	roots, err := p.h.ClaudeRoots(ctx, b, r)
	if err != nil {
		return "", false, err
	}
	recorded := ""
	if run.TranscriptPath != nil {
		recorded = *run.TranscriptPath
	}
	return transcript.ClaudePendingTailForSession(ctx, site, roots, session, recorded, max)
}

func transcriptRun(r db.Run) transcript.RunRow {
	return transcript.RunRow{ID: r.ID, BotID: r.BotID, State: r.State, Adopted: r.Adopted, PaneID: r.PaneID, AgentName: r.AgentName,
		HerdrSession: r.HerdrSession, NativeSessionID: r.NativeSessionID, TranscriptPath: r.TranscriptPath, StartedAt: r.StartedAt,
		RuntimeIdentity: r.RuntimeIdentity, TranscriptBaselineAt: r.TranscriptBaselineAt, ResumeSessionID: r.ResumeSessionID}
}

func transcriptBot(b db.Bot) transcript.BotRow {
	return transcript.BotRow{ID: b.ID, Name: b.Name, Kind: b.Kind, InjectHooks: b.InjectHooks, Cwd: b.Cwd, ProjectID: b.ProjectID,
		Identity: b.Identity, ManagedBy: b.ManagedBy, Model: b.Model, Effort: b.Effort}
}
