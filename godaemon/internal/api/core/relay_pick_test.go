package core

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

type pickSpy struct {
	on   bool
	seen []pickrules.Request
}

func (s *pickSpy) Active(context.Context) bool                   { return s.on }
func (s *pickSpy) Record(_ context.Context, r pickrules.Request) { s.seen = append(s.seen, r) }

func TestAutoDispatchIsRecordedForShadowRulesWithoutChangingTheChoice(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	busy := member("api", false, true)
	busy.QuotaKey = "claude:cc1"
	busy.Queue = 3
	off := member("cx", true, true)
	off.ManagerUse = false
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{busy, off, member("b", true, true)}}}

	spy := &pickSpy{}
	runtime.Load().Picks = spy
	const want = `{"cluster":"auto:cheap","cluster_idle":true,"to_agent":null,"to_bot_id":"b","to_run_id":null}`
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != 200 || body != want {
		t.Fatalf("%d %s", code, body)
	}
	pickrules.Wait()
	if len(spy.seen) != 0 {
		t.Fatalf("recorded with the switch off: %+v", spy.seen)
	}
	spy.on = true
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != 200 || body != want {
		t.Fatalf("%d %s", code, body)
	}
	pickrules.Wait()
	if len(spy.seen) != 1 {
		t.Fatalf("%+v", spy.seen)
	}
	req := spy.seen[0]
	got := map[string]pickrules.Candidate{}
	for _, c := range req.Candidates {
		got[c.ID] = c
	}
	if req.Actual != "b" || req.Target != "bot:auto:cheap" || req.FromBotID != "plain" || got["b"].Tie >= got["api"].Tie ||
		got["api"].Key != "claude:cc1" || got["api"].State != pickrules.StateBusy || got["cx"].Excluded != "disabled" || got["b"].Excluded != "" ||
		got["api"].Queue == nil || *got["api"].Queue != 3 || got["b"].Queue == nil || *got["b"].Queue != 0 {
		t.Fatalf("%+v", req)
	}
}

type stuckPicks struct{ release chan struct{} }

func (s stuckPicks) Active(context.Context) bool {
	<-s.release
	return false
}

func (stuckPicks) Record(context.Context, pickrules.Request) {}

func TestAStuckShadowRecordDoesNotDelayTheDispatch(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("b", true, true)}}}
	stuck := stuckPicks{release: make(chan struct{})}
	runtime.Load().Picks = stuck
	code, body := e.resolve("bot:auto:cheap", asPlain)
	close(stuck.release)
	pickrules.Wait()
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAutoResolveTakesTheFirstPoolByTrack(t *testing.T) {
	e := resolveEnv(t)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) SELECT column1, 'p', column1, 'claude', 'h-'||column1, 't', 'user' FROM (VALUES ('s0'), ('sa'), ('sb'), ('sx'))")
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	promoted, first, track := member("sa", true, true), member("sb", true, true), member("sx", true, true)
	promoted.Model, promoted.First = ptr("claude-opus-5-6"), true
	first.First = true
	track.Track = ptr("db")
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("s0", true, true), promoted, first, track}}}
	spy := &pickSpy{on: true}
	runtime.Load().Picks = spy
	for target, want := range map[string]string{"bot:auto:cheap": "sb", "bot:auto:cheap:db": "sx", "bot:auto:strong": "sa"} {
		if code, body := e.resolve(target, asPlain); code != 200 || !strings.Contains(body, `"to_bot_id":"`+want+`"`) {
			t.Fatalf("%s: %d %s", target, code, body)
		}
		pickrules.Wait()
	}
	for _, req := range spy.seen {
		for _, c := range req.Candidates {
			if c.OnTrack != (c.ID == "sx" && req.Target == "bot:auto:cheap:db") {
				t.Fatalf("%s %+v", req.Target, c)
			}
		}
	}
}

func TestATurboMemberIsStillValidatedAndResolvedByItsConfiguredTier(t *testing.T) {
	e := resolveEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope = &all
	turbo := member("b", true, true)
	turbo.RunModel = ptr("claude-fable-5-2")
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{turbo}}}
	if code, body := e.resolve("bot:auto:cheap", asPlain); code != 200 || !strings.Contains(body, `"to_bot_id":"b"`) {
		t.Fatalf("%d %s", code, body)
	}
	if _, err := clusterTarget(context.Background(), runtime.Load(), "plain", "b", "auto:cheap"); err != nil {
		t.Fatal(err)
	}
	if _, err := clusterTarget(context.Background(), runtime.Load(), "plain", "b", "auto:strong"); err == nil {
		t.Fatal("a haiku bot is not a strong member")
	}
}

func TestARefusedClusterSendIsReportedSoTheRepickSkipsThatBot(t *testing.T) {
	e := expertPromptEnv(t)
	all := expertcluster.ScopeAll()
	e.f.scope, e.f.idle = &all, true
	e.f.clusters = []expertcluster.Cluster{{Name: "haiku", Members: []expertcluster.Member{member("b", true, true)}}}
	e.f.err = ports.NewLcConflict("needs_login", nil)
	w := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"do it","expect_result":true,"cluster":"auto:cheap"}`, asMgr)
	if w.Code != http.StatusAccepted || !slices.Contains(e.f.calls, "skip:b") {
		t.Fatalf("%d %s %v", w.Code, w.Body, e.f.calls)
	}
}

func TestPickCandidatesMarkABotRunningAnotherTier(t *testing.T) {
	turbo := member("a", true, true)
	turbo.RunModel = ptr("claude-fable-5-2")
	got := PickCandidates([]expertcluster.Member{turbo, member("b", true, true)}, nil)
	off := map[string]bool{got[0].ID: got[0].OffTier, got[1].ID: got[1].OffTier}
	if !off["a"] || off["b"] {
		t.Fatalf("%+v", got)
	}
}
