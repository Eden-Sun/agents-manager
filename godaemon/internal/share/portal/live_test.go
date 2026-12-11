package portal

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type baseFn func() (*string, error)

func (f baseFn) ShareBaseURL(context.Context) (*string, error) { return f() }

type linkFn func(string) bool

func (f linkFn) BotConnected(_ context.Context, id string) (bool, error) { return f(id), nil }

type promptFn func(botID, composed, crid, token string) (ports.PromptOut, error)

func (f promptFn) PromptShare(_ context.Context, botID, composed, crid, token string) (ports.PromptOut, error) {
	return f(botID, composed, crid, token)
}

func TestLampMatchesTheRustTable(t *testing.T) {
	run := func(state, status string) *db.Run { return &db.Run{State: state, AgentStatus: status} }
	cases := []struct {
		connected bool
		run       *db.Run
		want      string
	}{
		{false, run("running", "idle"), "disconnected"},
		{true, nil, "offline"},
		{true, run("starting", "idle"), "starting"},
		{true, run("stopping", "working"), "stopping"},
		{true, run("stopped", "idle"), "offline"},
		{true, run("exited", "idle"), "offline"},
		{true, run("running", "idle"), "idle"},
		{true, run("running", "working"), "working"},
		{true, run("running", "blocked"), "blocked"},
		{true, run("running", "weird"), "unknown"},
	}
	for _, c := range cases {
		if got := Lamp(c.connected, c.run); got != c.want {
			t.Fatalf("%v %+v: %q want %q", c.connected, c.run, got, c.want)
		}
	}
}

func liveEnv(e *env) LiveEnv {
	return LiveEnv{SiteAttachments: SiteAttachments{Store: e.store, Sites: siteEnv{admin.Store{DB: e.store}}, DataDir: e.data}}
}

func TestLiveEnvShareBaseURLOnlyHandsOutAValidBase(t *testing.T) {
	e := newEnv(t)
	le := liveEnv(e)
	if le.ShareBaseURL(bg) != nil {
		t.Fatal("unwired config has no base")
	}
	raw := " https://x.example/ "
	le.Cfg = baseFn(func() (*string, error) { return &raw, nil })
	if b := le.ShareBaseURL(bg); b == nil || *b != "https://x.example" {
		t.Fatalf("%v", b)
	}
	bad := "ftp://x"
	le.Cfg = baseFn(func() (*string, error) { return &bad, nil })
	if le.ShareBaseURL(bg) != nil {
		t.Fatal("a non-http base is not a base")
	}
	le.Cfg = baseFn(func() (*string, error) { return &raw, errors.New("config unreadable") })
	if le.ShareBaseURL(bg) != nil {
		t.Fatal("an unreadable config has no base")
	}
}

func TestLiveEnvShareStatusReadsTheActiveRunFromTheShadowDB(t *testing.T) {
	e := newEnv(t)
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t')")
	le := liveEnv(e)
	le.Links = nil
	if got, err := le.ShareStatus(bg, "b1"); !errors.Is(err, admin.ErrNotWired) || got != "" {
		t.Fatalf("no bot links wired must be not_wired, never a disconnected lamp: %q %v", got, err)
	}
	up := true
	le.Links = linkFn(func(id string) bool { return up && id == "b1" })
	if got, _ := le.ShareStatus(bg, "b1"); got != "offline" {
		t.Fatalf("no run: %q", got)
	}
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1','b1','running','working','t')")
	if got, _ := le.ShareStatus(bg, "b1"); got != "working" {
		t.Fatalf("running: %q", got)
	}
	up = false
	if got, _ := le.ShareStatus(bg, "b1"); got != "disconnected" {
		t.Fatalf("down: %q", got)
	}
	le.Store = nil
	if got, _ := le.ShareStatus(bg, "b1"); got != "unknown" {
		t.Fatalf("unwired: %q", got)
	}
}

func TestLiveEnvSendShareMessageMapsThePromptOutcome(t *testing.T) {
	e := newEnv(t)
	le := liveEnv(e)
	if out := le.SendShareMessage(bg, "b1", "hi", "share:c1", "tok"); out.Kind != SendNotWired {
		t.Fatalf("unwired must be not_wired, got %+v", out)
	}
	var seen []string
	var ret error
	le.Prompts = promptFn(func(botID, composed, crid, token string) (ports.PromptOut, error) {
		seen = append(seen, botID+"|"+composed+"|"+crid+"|"+token)
		return ports.PromptOut{MessageID: "m1", Delivery: "queued"}, ret
	})
	if out := le.SendShareMessage(bg, "b1", "hi", "share:c1", "tok"); out.Kind != SendAccepted || out.MessageID != "m1" || out.Delivery != "queued" {
		t.Fatalf("%+v", out)
	}
	if len(seen) != 1 || seen[0] != "b1|hi|share:c1|tok" {
		t.Fatalf("%v", seen)
	}
	ret = &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	if out := le.SendShareMessage(bg, "b1", "hi", "c", "t"); out.Kind != SendNotFound {
		t.Fatalf("%+v", out)
	}
	ret = ports.NewLcConflict("turn_pending", map[string]any{"bot_id": "b1"})
	if out := le.SendShareMessage(bg, "b1", "hi", "c", "t"); out.Kind != SendConflict || out.Detail == "" {
		t.Fatalf("%+v", out)
	}
	ret = errors.New("boom")
	if out := le.SendShareMessage(bg, "b1", "hi", "c", "t"); out.Kind != SendFailed || out.Detail != "boom" {
		t.Fatalf("%+v", out)
	}
}

func TestLiveEnvStorageFullFailsClosedWhenUnwired(t *testing.T) {
	if _, err := (LiveEnv{}).StorageFull(bg, "b1"); err == nil {
		t.Fatal("unwired storage must be an error, not `not full`")
	}
	e := newEnv(t)
	if full, err := liveEnv(e).StorageFull(bg, "b1"); err != nil || full {
		t.Fatalf("%v %v", full, err)
	}
}
