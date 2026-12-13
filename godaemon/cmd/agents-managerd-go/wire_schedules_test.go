package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules/schedulestest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func fakeSchedulesSources(t *testing.T) {
	t.Helper()
	prev := schedulesFrom
	schedulesFrom = func(c *core) schedulesSources {
		d, _ := schedulestest.Deps(context.Background())
		return schedulesSources{Maintenance: d.Maintenance, Model: d.Model, Push: d.Push, Queue: d.Queue, Turns: d.Turns, Prompts: d.Prompts, Starter: d.Starter, Base: d.Base}
	}
	t.Cleanup(func() { schedulesFrom = prev })
}

func hasLoop(c *core, name string) bool {
	for _, l := range c.loops {
		if l.name == name {
			return true
		}
	}
	return false
}

func TestSchedulesStartsWithShadowSources(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	t.Setenv(deps.P2GroupsEnv, "schedules")
	c := shadowCore(t, nil)
	if c.schedules.live == nil {
		t.Fatal("shadow must build a live schedules host")
	}
	if got, ok := apischedules.ConfiguredHost().(*schedules.LiveHost); !ok || got != c.schedules.live.host {
		t.Fatalf("configured host = %T", apischedules.ConfiguredHost())
	}
	if !hasLoop(c, "schedules-poller") || !hasLoop(c, "agy-copy-sweep") {
		t.Fatal("schedules poller and agy copy sweep must be registered")
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulesDomainFollowsItsDependencies(t *testing.T) {
	positions := make(map[string]int, len(domains))
	for i, d := range domains {
		positions[d.name] = i
	}
	schedule, ok := positions["schedules"]
	if !ok {
		t.Fatal("schedules domain missing")
	}
	for _, name := range []string{"eventbus", "hosts", "lifecycle_run", "lifecycle_send", "runners", "host_services", "host_updates", "host_identities", "misc_writes", "events", "runners_watch"} {
		if pos, ok := positions[name]; !ok || pos >= schedule {
			t.Errorf("%s must be wired before schedules", name)
		}
	}
}

func TestSchedulesOpensOnlyWithALiveHostAndRegistersThePoller(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	t.Setenv(deps.P2GroupsEnv, "schedules")
	fakeSchedulesSources(t)
	c := shadowCore(t, nil)
	w := c.schedules.live
	if w == nil || w.host == nil || w.runner == nil {
		t.Fatal("complete sources must build the live host")
	}
	if got, ok := apischedules.ConfiguredHost().(*schedules.LiveHost); !ok || got != w.host {
		t.Fatalf("configured host = %T", apischedules.ConfiguredHost())
	}
	if !hasLoop(c, "schedules-poller") || knownLoops["schedules-poller"] == "" {
		t.Fatal("the poller must be registered under its known name")
	}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if err := nilFields(reflect.ValueOf(c.schedules), "schedules", true); len(err) > 0 {
		t.Fatal(err)
	}
}

func TestSchedulesPollerStartsAndJoinsOnShutdown(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	t.Setenv(deps.P2GroupsEnv, "schedules")
	fakeSchedulesSources(t)
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	if !hasLoop(c, "schedules-poller") {
		t.Fatal("poller not registered")
	}
	c.start(context.Background())
	started := time.Now()
	if left := c.shutdown(nil); len(left) > 0 {
		t.Fatalf("unfinished after shutdown: %v", left)
	}
	if time.Since(started) > 30*time.Second {
		t.Fatalf("shutdown took %v", time.Since(started))
	}
}

func TestTheShadowAssemblyHasNoPlaceholderSchedulesHost(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	shadowCore(t, nil)
	if h := apischedules.ConfiguredHost(); h != nil {
		if _, ok := h.(*schedules.LiveHost); !ok {
			t.Fatalf("shadow assembly configured a non-live host %T", h)
		}
	}
	files, err := filepath.Glob("../../internal/api/schedules/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"unreadableWindow", "type host struct", "errNotPorted"} {
			if strings.Contains(string(src), banned) {
				t.Errorf("%s still carries the placeholder %q", f, banned)
			}
		}
	}
}

func TestSchedulesWritesReachGoOnlyWithALiveHost(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	c := shadowCore(t, nil)
	t.Setenv(deps.P2GroupsEnv, "schedules")
	hits := 0
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(p2Token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		hits++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	post := func() int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/projects/p1/schedules", strings.NewReader(`{}`))
		r.Header.Set("X-AM-Token", p2Token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w.Code
	}
	if code := post(); code != http.StatusUnprocessableEntity || hits != 0 {
		t.Fatalf("after startup Go must serve the write: %d hits=%d", code, hits)
	}
	prev := schedulesFrom
	schedulesFrom = func(c *core) schedulesSources {
		d := prev(c)
		d.Starter = nil
		return d
	}
	c.loops = nil
	if err := wireSchedules(c); err != nil {
		t.Fatal(err)
	}
	if code := post(); code != http.StatusTeapot || hits != 1 {
		t.Fatalf("an incomplete host must proxy the write to Rust: %d hits=%d", code, hits)
	}
	schedulesFrom = prev
	c.loops = nil
	if err := wireSchedules(c); err != nil {
		t.Fatal(err)
	}
	if code := post(); code != http.StatusUnprocessableEntity || hits != 1 {
		t.Fatalf("with a live host Go must serve the write: %d hits=%d", code, hits)
	}
}

func TestScheduleTransitionCarriesEveryPushField(t *testing.T) {
	got := scheduleTransition(schedules.Transition{ScheduleCode: "S3", ScheduleName: "n", Outcome: "failed", Status: "done", ProjectID: "p1", ScheduleID: "s1", OccurrenceID: "o1", BotID: "b1"})
	if got.ScheduleCode != "S3" || got.ScheduleName != "n" || got.Outcome != "failed" || got.Status != "done" || got.ProjectID != "p1" || got.ScheduleID != "s1" || got.OccurrenceID != "o1" {
		t.Fatalf("%+v", got)
	}
	var _ schedules.Pusher = schedulePush{}
}

func TestShadowSchedulesSourcesNeverClassifyAndBuildTheBaseService(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	c := shadowCore(t, nil)
	src := schedulesFrom(c)
	if _, ok := src.Model.(schedules.Unclassified); !ok {
		t.Fatalf("shadow model = %T, want the never-classify model", src.Model)
	}
	if _, ok := src.Base.(*schedules.BaseService); !ok {
		t.Fatalf("base dispatcher = %T, want the wired base service", src.Base)
	}
	c.rt.Mode = ports.ModeLive
	if schedulesFrom(c).Model != nil {
		t.Fatal("outside shadow mode the model stays unwired until the Claude API port lands")
	}
}

type liveStarter struct{ schedules.Starter }

func (liveStarter) PortMode() ports.Mode { return ports.ModeLive }

type unmarkedQueue struct{ schedules.QueueOps }

type unmarkedStarter struct{ schedules.Starter }

type unmarkedPrompts struct{ schedules.PromptPublisher }

type unmarkedPush struct{ schedules.Pusher }

func TestShadowSchedulesRefusesSourcesThatAreNotReplayAndResetsTheGroup(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	for name, edit := range map[string]func(*schedulesSources){
		"live starter":     func(s *schedulesSources) { s.Starter = liveStarter{s.Starter} },
		"unmarked queue":   func(s *schedulesSources) { s.Queue = unmarkedQueue{s.Queue} },
		"unmarked starter": func(s *schedulesSources) { s.Starter = unmarkedStarter{s.Starter} },
		"unmarked prompts": func(s *schedulesSources) { s.Prompts = unmarkedPrompts{s.Prompts} },
		"unmarked push":    func(s *schedulesSources) { s.Push = unmarkedPush{s.Push} },
		"missing source":   func(s *schedulesSources) { s.Prompts = nil },
	} {
		prev := schedulesFrom
		schedulesFrom = func(c *core) schedulesSources {
			d, _ := schedulestest.Deps(context.Background())
			src := schedulesSources{Maintenance: d.Maintenance, Model: d.Model, Push: d.Push, Queue: d.Queue, Turns: d.Turns, Prompts: d.Prompts, Starter: d.Starter, Base: d.Base}
			edit(&src)
			return src
		}
		store, _ := testdb.ShadowStore(t, "")
		d, _ := schedulestest.Deps(context.Background())
		host, err := schedules.NewLiveHost(d)
		if err != nil {
			t.Fatal(err)
		}
		apischedules.Configure(store, schedules.NewRunner(store, host), host)
		c := shadowCore(t, nil)
		schedulesFrom = prev
		if c.schedules.live != nil || hasLoop(c, "schedules-poller") {
			t.Fatalf("%s: the group must stay on Rust", name)
		}
		if apischedules.ConfiguredHost() != nil {
			t.Fatalf("%s: a refused wiring must reset an earlier Configure", name)
		}
	}
}

type unusedLife struct{}

func (unusedLife) StartBotWith(context.Context, ports.BotID, ports.StartOpts) (ports.RunID, error) {
	return "", ports.NewLcConflict("unused", nil)
}

func (unusedLife) RestartBotWith(context.Context, ports.BotID, ports.StartOpts) (ports.RunID, error) {
	return "", ports.NewLcConflict("unused", nil)
}

type unusedAgy struct{}

func (unusedAgy) CloneRegistered(context.Context, agycopy.Owner, string, *string) (string, func(), error) {
	return "", func() {}, ports.NewLcConflict("unused", nil)
}

func (unusedAgy) SweepCopies(context.Context, *string) (int, error) { return 0, nil }

func (unusedAgy) PromptRelayedQueueable(context.Context, ports.BotID, string, string, *string, ports.QueueClass) (ports.PromptOut, error) {
	return ports.PromptOut{}, ports.NewLcConflict("unused", nil)
}

func (unusedAgy) BindAgySession(context.Context, db.Run, string) error { return nil }

func TestSchedulesWiresABaseServiceOnlyWhenTheSourceIsOne(t *testing.T) {
	t.Cleanup(apischedules.Reset)
	c := shadowCore(t, nil)
	t.Setenv(deps.P2GroupsEnv, "schedules")
	hits := 0
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.opts.dataDir, UIToken: auth.Fixed(p2Token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		hits++
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	get := func() int {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/bots/nope/base-snapshot", nil)
		r.Header.Set("X-AM-Token", p2Token)
		w := httptest.NewRecorder()
		routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
		return w.Code
	}
	fakeSchedulesSources(t)
	c.loops = nil
	if err := wireSchedules(c); err != nil {
		t.Fatal(err)
	}
	if code := get(); code != http.StatusTeapot || hits != 1 {
		t.Fatalf("a non-BaseService source keeps base-snapshot on Rust: %d hits=%d", code, hits)
	}
	prev := schedulesFrom
	t.Cleanup(func() { schedulesFrom = prev })
	schedulesFrom = func(c *core) schedulesSources {
		src := prev(c)
		src.Base = schedules.NewBaseService(c.store, unusedLife{}, schedules.AgyBase{Copies: unusedAgy{}, Prompts: unusedAgy{}, Sessions: unusedAgy{}})
		return src
	}
	c.loops = nil
	if err := wireSchedules(c); err != nil {
		t.Fatal(err)
	}
	if code := get(); code != http.StatusNotFound || hits != 1 {
		t.Fatalf("a BaseService source serves base-snapshot in Go: %d hits=%d", code, hits)
	}
}
