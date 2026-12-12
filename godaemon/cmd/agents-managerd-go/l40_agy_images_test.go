package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyimages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type l40SweepClock struct {
	*portstest.FakeClock
	sleeps int
}

func (c *l40SweepClock) Sleep(context.Context, time.Duration) error {
	c.sleeps++
	if c.sleeps == 1 {
		c.Advance(time.Minute)
		return nil
	}
	return context.Canceled
}

func l40Core(t *testing.T, clock ports.Clock, exec ports.HostExecPort, authority *hostwire.Authority) *core {
	t.Helper()
	saved := domains
	defer func() { domains = saved }()
	domains = slices.Clone(saved)
	i := slices.IndexFunc(domains, func(d domain) bool { return d.name == "lifecycle_agyimages" })
	domains[i].wire = func(c *core) error {
		prevClock, prevExec, prevAuthority := c.rt.Clock, c.rt.HostExec, c.hosts.authority
		defer func() { c.rt.Clock, c.rt.HostExec, c.hosts.authority = prevClock, prevExec, prevAuthority }()
		if clock != nil {
			c.rt.Clock = clock
		}
		if exec != nil {
			c.rt.HostExec = exec
		}
		if authority != nil {
			c.hosts.authority = *authority
		}
		return saved[i].wire(c)
	}
	return shadowCore(t, nil)
}

func TestShadowAgySweepOnlyRemovesRegisteredCopiesInsideItsDataDir(t *testing.T) {
	clock := &l40SweepClock{FakeClock: portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())}
	c := l40Core(t, clock, nil, nil)
	inside := filepath.Join(c.shadowRoot, "registered.png")
	unregistered := filepath.Join(c.shadowRoot, "unregistered.png")
	outside := filepath.Join(t.TempDir(), "registered-outside.png")
	for _, p := range []string{inside, unregistered, outside} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l12Exec(t, c, l12Seed+`
INSERT INTO attachments (id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES
 ('tracked','b','tracked.png','image/png',1,?,'/tracked.png','local','ready','2026-12-01T00:00:00.000Z'),
 ('other','b','other.png','image/png',1,?,'/other.png','local','ready','2026-12-01T00:00:00.000Z');
INSERT INTO agy_images (bot_id,sha256,attachment_id,size,created_at) VALUES
 ('b','a','tracked',1,'2026-12-01T00:00:00.000Z'),
 ('b','b','other',1,'2026-12-01T00:00:00.000Z');
`, inside, outside)
	denyReason := "寫入 shadow 目錄外的 " + outside
	before := c.deny.CallsFor(denyReason)
	c.lcRun.peers.AgyImagesLoop(context.Background())
	if clock.sleeps != 2 || c.deny.CallsFor(denyReason) != before+1 {
		t.Fatalf("sleep calls = %d, outside removal refusals = %d", clock.sleeps, c.deny.CallsFor(denyReason)-before)
	}
	if _, err := os.Stat(inside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registered copy should be gone: %v", err)
	}
	for _, p := range []string{unregistered, outside} {
		if body, err := os.ReadFile(p); err != nil || string(body) != p {
			t.Fatalf("protected copy %s = %q, %v", p, body, err)
		}
	}
}

const l40RemoteBrain = "/test-home/.gemini/antigravity-cli/brain/img-session"
const l40List = `cd '/test-home/.gemini/antigravity-cli/brain/img-session' 2>/dev/null && find . \( -name '.?*' -o -name scratch \) -prune -o -type f -print; :`

func l40RemoteCollector(t *testing.T, clock ports.Clock) (*core, *portstest.FakeHostExecPort, *portstest.CallLog, *hostauth.Manager, ports.HostFence) {
	t.Helper()
	ctx := context.Background()
	manager := hostauth.New(t.TempDir(), hostauth.Hooks{})
	manager.Apply([]hosts.HostCfg{{Name: "remote", SSH: "unused", HerdrSession: "session"}})
	fence, err := manager.Fence(ctx, "remote")
	if err != nil || fence == nil {
		t.Fatalf("remote fence = %v, %v", fence, err)
	}
	if ok, err := manager.RecordSession(ctx, *fence, "/test-home", netip.Addr{}); err != nil || !ok {
		t.Fatalf("record test home = %v, %v", ok, err)
	}
	authority := &hostwire.Authority{Manager: manager, Conns: fixedConns{"remote": mgr.Status{Connected: true}}}
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult(l40List, ports.ExecResult{Stdout: "./old.png\n"})
	c := l40Core(t, clock, exec, authority)
	l12Exec(t, c, l12Seed+`
UPDATE projects SET host='remote' WHERE id='p';
UPDATE bots SET kind='agy' WHERE id='b';
UPDATE runs SET native_session_id='img-session',herdr_session='session',pane_typed=1 WHERE id='r';
`)
	return c, exec, log, manager, *fence
}

func TestAQueuedAgyPromptSnapshotsOldImagesThroughTheWiredCollector(t *testing.T) {
	ctx := context.Background()
	c, _, log, _, _ := l40RemoteCollector(t, nil)
	out, err := c.lcSend.send.Prompts.QueueForNextTurn(ctx, "c", "b", "next prompt", "next prompt", "agy-img-queued", prompt.TrustedRelay(nil))
	if err != nil || out.Delivery != "queued" {
		t.Fatalf("queued prompt = %+v, %v", out, err)
	}
	l12Want(t, "queued snapshot", l12Rows(t, c, "SELECT state||'/'||before_json FROM agy_image_marks WHERE turn_id=?", out.TurnID), `open/["old.png"]`)
	l40WantExec(t, log, l40List)
}

func l40WantExec(t *testing.T, log *portstest.CallLog, want ...string) {
	t.Helper()
	var commands []string
	for _, call := range log.Snapshot() {
		command, ok := call.Detail["cmd"].(string)
		if call.Port != "host_exec" || call.Method != "exec" || call.Detail["host"] != "remote" || !ok {
			t.Fatalf("remote exec call = %+v", call)
		}
		commands = append(commands, command)
	}
	l12Want(t, "remote commands", commands, want...)
}

type l40AgyPane struct{ *portstest.FakeHerdrPort }

const l40PaneID = "%1"
const l40Prompt = "make an image"

func (h l40AgyPane) screen(echo, composer string) {
	const rule = "────────────────────────────────────────"
	display := "Antigravity CLI 1.2.16\nGemini 3.1 Pro\n\n" + echo + rule + "\n> " + composer + "\n" + rule + "\n"
	h.SetScreen(l40PaneID, display)
	h.SetANSIScreen(l40PaneID, display)
}

func (h l40AgyPane) PaneSize(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) (ports.HerdrLayoutPane, bool, error) {
	if _, _, err := h.FakeHerdrPort.PaneSize(ctx, fence, session, pane); err != nil {
		return ports.HerdrLayoutPane{}, false, err
	}
	return ports.HerdrLayoutPane{Cols: 120, Rows: 40}, true, nil
}

func (h l40AgyPane) PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane, text string) error {
	if err := h.FakeHerdrPort.PaneSendText(ctx, fence, session, pane, text); err != nil {
		return err
	}
	h.screen("", text)
	return nil
}

func (h l40AgyPane) PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string, keys []string) error {
	if err := h.FakeHerdrPort.PaneSendKeys(ctx, fence, session, pane, keys); err != nil {
		return err
	}
	if slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, "enter") }) {
		h.screen("> "+l40Prompt+"\n", "")
	}
	return nil
}

type l40DeliveryClock struct{ *portstest.FakeClock }

func (c l40DeliveryClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

type l40CollectionClock struct{ *portstest.FakeClock }

func (l40CollectionClock) Sleep(context.Context, time.Duration) error { return context.Canceled }

func TestAnIdleAgyPromptSnapshotsAndCollectsOnlyItsNewImage(t *testing.T) {
	ctx := context.Background()
	clock := l40CollectionClock{portstest.NewFakeClock(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli())}
	c, exec, log, authority, fence := l40RemoteCollector(t, clock)
	h := l40AgyPane{portstest.NewFakeHerdrPort(portstest.NewCallLog())}
	h.SetPane(ports.HerdrPaneInfo{ID: l40PaneID})
	h.SetAgent(ports.HerdrAgentInfo{Name: l40PaneID, PaneID: l40PaneID, Status: "idle", AgentSession: &ports.HerdrAgentSession{Value: "img-session"}})
	h.screen("", "")
	runtime := portstest.NewFakeHostRuntime(portstest.NewCallLog())
	runtime.SetFence("remote", fence)
	runtime.SetConnected(fence, "session", true)
	c.rt.HostRuntime, c.rt.HerdrPort = runtime, h
	c.lcSend.peers.RunIfCurrent = authority.RunIfCurrent
	c.lcSend.send.Delivery.Clock = l40DeliveryClock{portstest.NewFakeClock(clock.NowUnixMS())}

	out, err := c.lcSend.send.Orchestrator.Prompt(ctx, "b", l40Prompt, "agy-img-direct")
	if err != nil || out.Delivery != "ok" {
		t.Fatalf("direct prompt = %+v, %v, herdr calls = %+v", out, err, h.CallsSnapshot())
	}
	var actions []string
	for _, call := range h.CallsSnapshot() {
		switch call.Method {
		case "pane.send_text":
			actions = append(actions, call.Text)
		case "pane.send_keys":
			actions = append(actions, strings.ToLower(strings.Join(call.Keys, ",")))
		default:
			continue
		}
		if call.Fence != fence || call.Session != "session" || call.PaneID != l40PaneID {
			t.Fatalf("unexpected herdr action = %+v", call)
		}
	}
	l12Want(t, "herdr delivery", actions, l40Prompt, "enter")
	l12Want(t, "before", l12Rows(t, c, "SELECT state||'/'||before_json FROM agy_image_marks WHERE turn_id=?", out.TurnID), `open/["old.png"]`)

	const png = "\x89PNG\r\n\x1a\nmockup-bytes"
	exec.SetExecResult(l40List, ports.ExecResult{Stdout: "./old.png\n./mockup.png\n"})
	fetch := agyimages.RemoteFetchScript(l40RemoteBrain, []string{"mockup.png"})
	exec.SetExecResult(fetch, ports.ExecResult{Stdout: "@@0 20\n" + base64.StdEncoding.EncodeToString([]byte(png)) + "\n"})
	l12Exec(t, c, "UPDATE turns SET status='completed' WHERE id=?", out.TurnID)
	c.lcRun.peers.AgyImagesLoop(ctx)
	l12Want(t, "completed mark", l12Rows(t, c, "SELECT state FROM agy_image_marks WHERE turn_id=?", out.TurnID), "done")
	l12Want(t, "assistant attachment", l12Rows(t, c, `SELECT a.name||'/'||a.mime||'/'||m.source FROM attachments a JOIN messages m ON m.id=a.message_id WHERE m.turn_id=? AND a.state='ready' AND m.role='assistant'`, out.TurnID), "mockup.png/image/png/system")
	files := l12Rows(t, c, "SELECT local_path FROM attachments")
	if len(files) != 1 || !strings.HasPrefix(filepath.Base(files[0]), "agy-") || filepath.Ext(files[0]) != ".png" {
		t.Fatalf("collected paths = %q", files)
	}
	if got, err := os.ReadFile(files[0]); err != nil || string(got) != png {
		t.Fatalf("collected file = %q, %v", got, err)
	}
	calls := log.Snapshot()
	if len(calls) != 4 || calls[3].Port != "host_exec" || calls[3].Method != "exec" || calls[3].Detail["host"] != "remote" || !strings.Contains(calls[3].Detail["cmd"].(string), "tail -c 8388608") {
		t.Fatalf("remote collection calls = %+v", calls)
	}
	for i, want := range []string{l40List, l40List, fetch} {
		if calls[i].Port != "host_exec" || calls[i].Method != "exec" || calls[i].Detail["host"] != "remote" || calls[i].Detail["cmd"] != want {
			t.Fatalf("remote collection call %d = %+v", i, calls[i])
		}
	}
}
