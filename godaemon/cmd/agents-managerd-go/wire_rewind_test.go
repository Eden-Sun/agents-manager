package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apirewind "github.com/Eden-Sun/agents-manager/godaemon/internal/api/rewind"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type rewindRig struct {
	*bp1Env
	*portstest.FakeHerdrPort
	hosts     *portstest.FakeHostRuntime
	fence     ports.HostFence
	kind      string
	afterRead func()
	empty     bool
	emitted   []string
}

func newRewindRig(t *testing.T, kind string) *rewindRig {
	t.Helper()
	log := portstest.NewCallLog()
	h := &rewindRig{bp1Env: bp1Core(t), FakeHerdrPort: portstest.NewFakeHerdrPort(log), hosts: portstest.NewFakeHostRuntime(log), fence: ports.HostFence{HostID: "local", Generation: 7}, kind: kind}
	t.Cleanup(apirewind.Reset)
	deps.SetEmitter(&deps.Emitter{Local: func(_ context.Context, kind string, payload any) error {
		h.emitted = append(h.emitted, kind)
		return nil
	}})
	t.Cleanup(func() { deps.SetEmitter(nil) })
	l12Exec(t, h.c, `UPDATE bots SET inject_hooks=1,kind=? WHERE id='bp1-b'`, kind)
	apibotExec(t, h.c, `UPDATE runs SET agent_status='idle',native_session_id='native' WHERE id='bp1-run-b';
 INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('turn','bp1-conv-b','bp1-run-b','web','completed','ok','t');
 INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('msg','bp1-conv-b','turn','user','target','web','t');`)
	h.hosts.SetFence("local", h.fence)
	h.hosts.SetRunSession("bp1-run-b", "bp1")
	h.hosts.SetConnected(h.fence, "bp1", true)
	h.c.rt.Mode = ports.ModeLive
	h.c.rt.HostRuntime = h.hosts
	h.c.rt.HerdrPort = h
	return h
}

func (h *rewindRig) request(expect string) *httptest.ResponseRecorder {
	return h.post("/api/bots/bp1-b/rewind", `{"message_id":"msg","clear_composer":true,"expect_composer":"`+expect+`"}`, http.Header{"X-Am-Token": {bp1UIToken}})
}

func (h *rewindRig) actions() []string {
	var out []string
	for _, call := range h.CallsSnapshot() {
		if call.Fence != h.fence || call.Session != "bp1" || call.PaneID != "bp1-pane-b" {
			h.t.Fatalf("wrong destination %+v", call)
		}
		switch call.Method {
		case "pane.send_text":
			out = append(out, call.Text)
		case "pane.send_keys":
			out = append(out, call.Keys...)
		case "pane.read_ansi":
		default:
			h.t.Fatalf("unexpected call %+v", call)
		}
	}
	return out
}

func (h *rewindRig) PaneReadANSI(ctx context.Context, f ports.HostFence, session ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error) {
	if guard, ok := h.c.rt.BotLock.TryLockBot("bp1-b"); ok {
		guard.Unlock()
		h.t.Fatal("read without bot lock")
	}
	if source != ports.PaneReadVisible || lines != 80 {
		h.t.Fatalf("read %v %d", source, lines)
	}
	rule := strings.Repeat("─", 40)
	prompt := "❯ "
	if h.kind == "agy" {
		prompt = "> "
	}
	box := func(draft string) string { return rule + "\n" + prompt + draft + "\n" + rule + "\n" }
	s := box("draft")
	if h.empty {
		s = box("")
	}
	switch strings.Join(h.actions(), " ") {
	case "ctrl+c", "ctrl+u", "ctrl+u Escape Escape Up Enter ctrl+u":
		s = box("")
	case "ctrl+c /rewind Enter":
		s = "   Rewind\n   ❯ (current)\n   Enter to continue · Esc to cancel\n"
	case "ctrl+c /rewind Enter Up":
		s = "   Rewind\n   ❯ target\n   Enter to continue · Esc to cancel\n"
	case "ctrl+c /rewind Enter Up Enter":
		s = "   Rewind\n   Confirm you want to restore the conversation to the point before you sent this message:\n\n   │ target\n   │ (42s ago)\n\n   The conversation will be forked.\n   The code will be unchanged.\n\n   ❯ 1. Restore conversation\n     2. Summarize from here\n     3. Summarize up to here\n     4. Never mind\n"
	case "ctrl+c /rewind Enter Up Enter 1":
		s = box("")
	case "ctrl+u Escape Escape", "ctrl+u Escape Escape Up":
		cursor := "  target\n    (1m ago)\n> (current)"
		if len(h.actions()) == 4 {
			cursor = "> target\n    (1m ago)\n  (current)"
		}
		s = box("") + "Rewind Conversation (chat only)\nWorkspace and artifact files are left untouched.\n\n  earlier\n    (2m ago)\n" + cursor + "\nKeyboard: ↑/↓ Navigate  enter Select  esc Cancel\n"
	case "ctrl+u Escape Escape Up Enter":
		s = box("target")
	}
	h.SetANSIScreen(pane, s)
	r, err := h.FakeHerdrPort.PaneReadANSI(ctx, f, session, pane, source, lines)
	if h.afterRead != nil {
		fn := h.afterRead
		h.afterRead = nil
		fn()
	}
	return r, err
}

func TestWiredRewindDrivesOnlyTheConfirmedConversation(t *testing.T) {
	for kind, want := range map[string]string{"claude": "ctrl+c /rewind Enter Up Enter 1", "agy": "ctrl+u Escape Escape Up Enter ctrl+u"} {
		t.Run(kind, func(t *testing.T) {
			h := newRewindRig(t, kind)
			w := h.request("draft")
			body := h.json(w)
			if w.Code != 200 || body["rewound"] != true || body["message_id"] != "msg" || body["text"] != "target" || body["hidden"] != float64(1) || body["pane_cleared"] != true || strings.Join(h.actions(), " ") != want || !slices.Equal(h.emitted, []string{"messages_rewound"}) || h.count("SELECT count(*) FROM messages WHERE id='msg' AND rewound_at IS NOT NULL") != 1 || len(h.upstream) != 0 {
				t.Fatalf("code=%d body=%s actions=%v emitted=%v", w.Code, w.Body, h.actions(), h.emitted)
			}
		})
	}
}

func TestWiredRewindRefusesWithoutSendingAnything(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		reason string
		edit   func(*rewindRig)
	}{
		{"shadow", 503, "not_wired", func(h *rewindRig) { h.c.rt.Mode = ports.ModeReplay }},
		{"hosts", 503, "not_wired", func(h *rewindRig) { h.c.rt.HostRuntime = nil }},
		{"herdr", 503, "not_wired", func(h *rewindRig) { h.c.rt.HerdrPort = nil }},
		{"lock", 503, "not_wired", func(h *rewindRig) { h.c.rt.BotLock = nil }},
		{"emitter", 503, "not_wired", func(h *rewindRig) { deps.SetEmitter(nil) }},
		{"session", 502, "", func(h *rewindRig) { h.hosts.SetRunSession("bp1-run-b", "other") }},
		{"agy", 409, "not_in_menu", func(h *rewindRig) { apibotExec(h.t, h.c, "UPDATE turns SET native_session_id='old'") }},
		{"claude", 409, "not_in_menu", func(h *rewindRig) { apibotExec(h.t, h.c, "UPDATE turns SET native_session_id='old'") }},
		{"old_run", 409, "not_in_menu", func(h *rewindRig) {
			apibotExec(h.t, h.c, `INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('old','bp1-b','exited','idle','t'); UPDATE turns SET run_id='old'`)
		}},
		{"disconnected", 502, "", func(h *rewindRig) { h.hosts.SetConnected(h.fence, "bp1", false) }},
		{"native_changed", 502, "", func(h *rewindRig) {
			h.afterRead = func() { apibotExec(h.t, h.c, "UPDATE runs SET native_session_id='changed'") }
		}},
		{"before_text", 502, "", func(h *rewindRig) {
			h.empty = true
			h.afterRead = func() { h.hosts.SetRunSession("bp1-run-b", "other") }
		}},
		{"run", 502, "", func(h *rewindRig) {
			h.afterRead = func() {
				apibotExec(h.t, h.c, `UPDATE runs SET state='exited'; INSERT INTO runs(id,bot_id,state,agent_status,pane_id,herdr_session,started_at,native_session_id) VALUES('next','bp1-b','running','idle','bp1-pane-b','bp1','t','native')`)
			}
		}},
		{"generation", 502, "", func(h *rewindRig) {
			h.afterRead = func() { h.hosts.SetFence("local", ports.HostFence{HostID: "local", Generation: 8}) }
		}},
		{"draft", 409, "composer_changed", func(h *rewindRig) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := "claude"
			if tc.name == "agy" {
				kind = "agy"
			}
			h := newRewindRig(t, kind)
			tc.edit(h)
			expected := "draft"
			if tc.name == "draft" {
				expected = "other"
			}
			var w *httptest.ResponseRecorder
			if h.empty {
				w = h.post("/api/bots/bp1-b/rewind", `{"message_id":"msg"}`, http.Header{"X-Am-Token": {bp1UIToken}})
			} else {
				w = h.request(expected)
			}
			if w.Code != tc.code || (tc.reason != "" && h.json(w)["reason"] != tc.reason) || len(h.actions()) != 0 || len(h.upstream) != 0 || len(h.emitted) != 0 || h.afterRead != nil || h.count("SELECT count(*) FROM messages WHERE rewound_at IS NOT NULL") != 0 {
				t.Fatalf("code=%d body=%s calls=%v", w.Code, w.Body, h.CallsSnapshot())
			}
		})
	}
}

func TestWiredRewindLeavesTheRequestToRustWhenTheGroupIsOff(t *testing.T) {
	h := newRewindRig(t, "claude")
	d := *deps.Current()
	d.Standalone = false
	deps.Configure(d)
	t.Setenv(deps.P2GroupsEnv, "core")
	w := h.request("draft")
	if w.Code != http.StatusTeapot || len(h.upstream) != 1 || h.upstream[0].body != `{"message_id":"msg","clear_composer":true,"expect_composer":"draft"}` || len(h.CallsSnapshot()) != 0 {
		t.Fatalf("code=%d forwarded=%v calls=%v", w.Code, h.upstream, h.CallsSnapshot())
	}
}

func TestWiredRewindUsesTheRewindGroupAndChecksRustReadiness(t *testing.T) {
	h := newRewindRig(t, "claude")
	d := *deps.Current()
	d.Standalone = false
	probes := 0
	d.Upstream = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/healthz" {
			t.Fatalf("unexpected proxy %s %s", r.Method, r.URL.Path)
		}
		probes++
		w.WriteHeader(http.StatusOK)
	})
	deps.Configure(d)
	t.Setenv(deps.P2GroupsEnv, "rewind")
	w := h.request("other")
	if w.Code != 409 || h.json(w)["reason"] != "composer_changed" || probes != 1 || len(h.actions()) != 0 {
		t.Fatalf("code=%d body=%s probes=%d calls=%v", w.Code, w.Body, probes, h.CallsSnapshot())
	}
}
