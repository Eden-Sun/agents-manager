package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/calltalk"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var _ interface {
	voicecall.Talk
	voicecall.Liner
	voicecall.LanguageTracker
	voicecall.Introducer
	voicecall.SpeakerTracker
	voicecall.RepeatTracker
	voicecall.CueTracker
	voicecall.DeliveryTracker
} = (*calltalk.Recorder)(nil)

type callTalkReader struct{ c *core }

func (r callTalkReader) Read(ctx context.Context, bot db.Bot, run db.Run, cur calltalk.Cursor) (calltalk.Batch, error) {
	roots := *r.c.lcObs.roots
	roots.Identities = pendingIdentities(r)
	return observewire.NewCallTalk(observewire.TranscriptDeps{
		Clients: r.c.pendingClients(), Roots: roots, Homes: r.c.hosts.auth, Exec: r.c.rt.HostExec,
	}).Read(ctx, bot, run, cur)
}

func (c *core) callTalk() *calltalk.Recorder {
	return &calltalk.Recorder{
		Store: c.store, Reader: callTalkReader{c}, Now: c.rt.Clock.Now, Timing: calltalk.DefaultTiming(),
		Emit: func(ctx context.Context, bot ports.BotID, m db.Message) {
			c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
		},
		Go: func(ctx context.Context, name string, fn func(context.Context)) {
			c.state.Background.Go(ctx, name, func(ctx context.Context) {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				stop := context.AfterFunc(c.lifetime(), cancel)
				defer stop()
				fn(ctx)
			})
		},
	}
}
