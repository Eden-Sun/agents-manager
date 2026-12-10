package ports

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const herdrAgentWire = `{"name":"proj-alfa","agent":"codex","agent_status":"working","workspace_id":"w1","tab_id":"w1:t2","pane_id":"w1:p3",
"cwd":"/repo/proj","foreground_cwd":"/repo/proj/sub","terminal_id":"term-9","terminal_title_stripped":"codex",
"agent_session":{"agent":"codex","kind":"id","value":"sess-1"},"interactive_ready":true,"launch_pending":false,"state_change_seq":4,"revision":7}`

func TestHerdrAgentInfoDecodesTheHerdrWireFormat(t *testing.T) {
	var a HerdrAgentInfo
	if err := json.Unmarshal([]byte(herdrAgentWire), &a); err != nil {
		t.Fatal(err)
	}
	if a.Name != "proj-alfa" || a.Kind != "codex" || a.Status != "working" || a.PaneID != "w1:p3" || a.TabID != "w1:t2" || a.WorkspaceID != "w1" {
		t.Fatalf("%+v", a)
	}
	if a.Cwd == nil || *a.Cwd != "/repo/proj" || a.TerminalID == nil || *a.TerminalID != "term-9" ||
		a.AgentSession == nil || a.AgentSession.Kind == nil || *a.AgentSession.Kind != "id" || a.AgentSession.Value != "sess-1" {
		t.Fatalf("%+v", a)
	}
	var ref herdr.AgentInfo
	if err := json.Unmarshal([]byte(herdrAgentWire), &ref); err != nil {
		t.Fatal(err)
	}
	if *ref.Agent != a.Kind || string(ref.AgentStatus) != a.Status || *ref.Cwd != *a.Cwd {
		t.Fatal("the port and the herdr client read the same fields")
	}
	var nameless HerdrAgentInfo
	if err := json.Unmarshal([]byte(`{"name":null,"agent":"claude","agent_status":"idle","workspace_id":"w","tab_id":"t","pane_id":"p","cwd":null}`), &nameless); err != nil {
		t.Fatal(err)
	}
	if nameless.Name != "" || nameless.Kind != "claude" || nameless.Status != "idle" || nameless.Cwd != nil {
		t.Fatalf("%+v", nameless)
	}
	out, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if back["agent"] != "codex" || back["agent_status"] != "working" || back["cwd"] != "/repo/proj" || back["kind"] != nil || back["status"] != nil {
		t.Fatalf("%s", out)
	}
}

func TestHerdrPaneInfoCarriesTheForegroundCwd(t *testing.T) {
	var with, without HerdrPaneInfo
	if err := json.Unmarshal([]byte(`{"id":"w1:p1","cwd":"/home/u","foreground_cwd":"/home/u/project"}`), &with); err != nil {
		t.Fatal(err)
	}
	if with.ForegroundCwd == nil || *with.ForegroundCwd != "/home/u/project" || with.Cwd != "/home/u" {
		t.Fatalf("%+v", with)
	}
	if err := json.Unmarshal([]byte(`{"id":"w1:p1","cwd":"/home/u"}`), &without); err != nil || without.ForegroundCwd != nil {
		t.Fatalf("a pane without the field keeps it unset: %+v %v", without, err)
	}
	raw, err := json.Marshal(without)
	if err != nil || strings.Contains(string(raw), "foreground_cwd") {
		t.Fatalf("%s %v", raw, err)
	}
}
