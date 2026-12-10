package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type toolProvider struct {
	*spawnProvider
}

func (p toolProvider) Send(context.Context, core.Transport, core.QuotedRequest, func(core.StreamProgress)) (core.Response, error) {
	if p.sends.Add(1) == 1 {
		return core.Response{ID: "msg_tool", Model: spawnModel, StopReason: "tool_use", Usage: map[string]any{"input_tokens": 1, "output_tokens": 1},
			Content: []any{map[string]any{"type": "tool_use", "id": "toolu_fixture", "name": "bash", "input": map[string]any{"command": "true"}}}}, nil
	}
	return answer("after tool"), nil
}

type blockingTools struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	ctx     context.Context
}

func newBlockingTools() *blockingTools {
	return &blockingTools{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingTools) Execute(ctx context.Context, _ core.ToolCall) (string, bool) {
	b.mu.Lock()
	b.ctx = ctx
	b.mu.Unlock()
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return "ok", true
}

func (b *blockingTools) cancelled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ctx != nil && b.ctx.Err() != nil
}

func (g *rig16) toolPorts(tools *blockingTools) (*dbPorts, *spawnProvider) {
	prov := &spawnProvider{}
	p := g.ports(prov)
	p.override = toolProvider{prov}
	p.tools = tools
	return p, prov
}

type window16 struct {
	held atomic.Bool
}

func (*window16) PortMode() ports.Mode { return ports.ModeReplay }

func (w *window16) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	if w.held.Load() {
		return &ports.WindowHeld{}, nil, nil
	}
	return nil, nil, nil
}

type attachments16 struct {
	items map[string]PromptAttachment
	bound atomic.Int32
}

func (a *attachments16) Resolve(_ context.Context, _ string, ids []string) ([]PromptAttachment, error) {
	var out []PromptAttachment
	for _, id := range ids {
		item, ok := a.items[id]
		if !ok {
			return nil, errors.New("unknown attachment")
		}
		out = append(out, item)
	}
	return out, nil
}

func (a *attachments16) BindTx(context.Context, db.CoreConn, string, []string) error {
	a.bound.Add(1)
	return nil
}

type prompter16 struct {
	*Native
	window    *window16
	attach    *attachments16
	published atomic.Int32
	lostAck   sync.Map
}

func (g *rig16) prompter(p SpawnPorts) *prompter16 {
	g.t.Helper()
	pr := &prompter16{window: &window16{}, attach: &attachments16{items: map[string]PromptAttachment{}}}
	native, err := NewNative(NativeDeps{Runtime: g.rt, Store: g.store, Locks: g.locks, Stopper: g.stopper, Preflight: g.pre,
		Hooks: NativeHooks{PendingLostAck: func(crid string) bool {
			_, ok := pr.lostAck.LoadAndDelete(crid)
			return ok
		}},
		Prompt: PromptDeps{Maintenance: pr.window, Attachments: pr.attach, Ports: p,
			Compose: func(text string, _ *string) string { return text },
			Publish: func(context.Context, string, string) { pr.published.Add(1) }}})
	if err != nil {
		g.t.Fatal(err)
	}
	pr.Native = native
	g.t.Cleanup(native.Close)
	return pr
}

func (p *prompter16) send(bot, text, crid string) (ports.PromptOut, error) {
	return p.Prompt(context.Background(), bot, text, crid, 300, nil, nil)
}
