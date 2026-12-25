package runtime

import (
	"context"
	"encoding/json"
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
	items   map[string]PromptAttachment
	bound   atomic.Int32
	mu      sync.Mutex
	got     []PromptAttachment
	bindErr error
	onBind  func()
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

func (a *attachments16) BindTx(ctx context.Context, q db.CoreConn, message string, items []PromptAttachment) error {
	a.bound.Add(1)
	a.mu.Lock()
	a.got = items
	a.mu.Unlock()
	if _, err := q.ExecContext(ctx, "UPDATE messages SET attachments_json=? WHERE id=?", attachmentsJSON16(items), message); err != nil {
		return err
	}
	if a.onBind != nil {
		a.onBind()
	}
	return a.bindErr
}

func (a *attachments16) bindings() []PromptAttachment {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

func attachmentsJSON16(items []PromptAttachment) string {
	type row struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		MIME string `json:"mime"`
		Size int64  `json:"size"`
		Path string `json:"path"`
	}
	rows := make([]row, 0, len(items))
	for _, a := range items {
		rows = append(rows, row(a))
	}
	out, err := json.Marshal(rows)
	if err != nil {
		panic(err)
	}
	return string(out)
}

type spawnVia16 struct {
	rt *Runtime
	p  SpawnPorts
}

func (s spawnVia16) SpawnNative(ctx context.Context, key FullKey) error {
	return s.rt.SpawnNative(ctx, s.p, key)
}

func (s spawnVia16) RefuseNative(ctx context.Context, key FullKey, code string) string {
	return s.rt.RefuseNative(ctx, s.p.Events(), key, code)
}

type prompter16 struct {
	*Prompter
	window    *window16
	attach    *attachments16
	published atomic.Int32
	lostAck   sync.Map
}

func (g *rig16) prompter(p SpawnPorts) *prompter16 {
	g.t.Helper()
	return g.prompterOn(spawnVia16{g.rt, p})
}

func (g *rig16) prompterOn(spawner NativeSpawner) *prompter16 {
	g.t.Helper()
	pr := &prompter16{window: &window16{}, attach: &attachments16{items: map[string]PromptAttachment{}}}
	native, err := NewNative(NativeDeps{Runtime: g.rt, Store: g.store, Locks: g.locks, Stopper: g.stopper, Preflight: g.pre,
		Hooks: NativeHooks{PendingLostAck: func(crid string) bool {
			_, ok := pr.lostAck.LoadAndDelete(crid)
			return ok
		}}})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(native.Close)
	pr.Prompter, err = NewPrompter(native, PromptDeps{Maintenance: pr.window, Attachments: pr.attach, Spawner: spawner,
		Compose: func(text string, _ *string) string { return text },
		Publish: func(context.Context, string, string) { pr.published.Add(1) }})
	if err != nil {
		g.t.Fatal(err)
	}
	return pr
}

func (p *prompter16) send(bot, text, crid string) (ports.PromptOut, error) {
	return p.Prompt(context.Background(), bot, text, crid, 300, nil, nil)
}
