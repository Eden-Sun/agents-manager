package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const judgePaneLines = 60

type JudgeDeps struct{ B *Base }

var (
	_ judge.Deps          = JudgeDeps{}
	_ judge.StuckDeps     = JudgeDeps{}
	_ judge.ReportDeps    = JudgeDeps{}
	_ judge.AskDeps       = JudgeDeps{}
	_ judge.CollisionDeps = JudgeDeps{}
)

func (d JudgeDeps) Emit(ctx context.Context, event string, payload map[string]any) {
	d.B.emitWarn(ctx, event, nil, payload)
}

func (d JudgeDeps) ReadPane(ctx context.Context, run db.Run, paneID, kind string) (string, bool, error) {
	route, ok, err := d.B.routeForRun(ctx, run)
	if err != nil || !ok {
		return "", false, err
	}
	read, err := d.B.readStyled(ctx, route, paneID, ports.PaneReadVisible, judgePaneLines)
	if err != nil {
		return "", false, err
	}
	return composer.PlainWithoutHints(kind, read.Text), true, nil
}

func (d JudgeDeps) InsertSystemMessage(ctx context.Context, conversationID, note string) error {
	svc, err := use(d.B.Peers.Messages)
	if err != nil {
		return err
	}
	_, err = svc.Insert(ctx, messages.NewMessage{ConversationID: conversationID, Role: "system", Content: note, Source: "system"})
	return err
}

func (d JudgeDeps) KeyReady(ctx context.Context) bool {
	return d.B.Peers.JudgeKeyReady != nil && d.B.Peers.JudgeKeyReady(ctx)
}

func (d JudgeDeps) QuestionPending(ctx context.Context, bot db.Bot, run db.Run, tool string) bool {
	return d.B.Peers.QuestionPending != nil && d.B.Peers.QuestionPending(ctx, bot, run, tool)
}

type JudgeHostFence struct {
	B     *Base
	Fence ports.HostFence
}

var _ judge.HostFence = JudgeHostFence{}

func (f JudgeHostFence) TargetEpoch() (int64, bool) { return f.B.targetEpoch(f.Fence.HostID) }

func (f JudgeHostFence) IsCurrentNow() bool {
	ok, err := f.B.Auth.IsCurrent(context.Background(), f.Fence)
	return err == nil && ok
}

func (f JudgeHostFence) RunCurrent(ctx context.Context, fn func(context.Context) error) (bool, error) {
	return f.B.Auth.RunIfCurrent(ctx, f.Fence, fn)
}

func (b *Base) JudgeFence(ctx context.Context, host string) (judge.HostFence, bool) {
	f, err := b.fence(ctx, host)
	if err != nil || f == nil {
		return nil, false
	}
	return JudgeHostFence{B: b, Fence: *f}, true
}
