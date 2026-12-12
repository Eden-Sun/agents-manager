package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type w74Walk struct {
	want  reflect.Type
	seen  map[string]bool
	found map[uintptr][]string
}

func (w *w74Walk) visit(v reflect.Value, path string) {
	if !v.IsValid() {
		return
	}
	kind := v.Kind()
	switch {
	case kind == reflect.Interface:
		w.visit(v.Elem(), path)
	case kind == reflect.Pointer:
		if v.IsNil() || v.Type() == reflect.TypeFor[*core]() && path != "core" {
			return
		}
		if v.Type() == w.want {
			w.found[v.Pointer()] = append(w.found[v.Pointer()], path)
			return
		}
		key := fmt.Sprint(v.Type(), v.Pointer())
		if w.seen[key] {
			return
		}
		w.seen[key] = true
		w.visit(v.Elem(), path)
	case kind == reflect.Struct:
		if pkg := v.Type().PkgPath(); pkg != "" && pkg != "main" && !strings.Contains(pkg, "agents-manager/") {
			return
		}
		for i := range v.NumField() {
			w.visit(v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case kind == reflect.Map:
		for it := v.MapRange(); it.Next(); {
			w.visit(it.Value(), path+"[]")
		}
	case kind == reflect.Slice || kind == reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := range v.Len() {
			w.visit(v.Index(i), path+"[]")
		}
	}
}

func w74Holders(want reflect.Type, roots map[string]any) map[uintptr][]string {
	found := map[uintptr][]string{}
	for _, name := range slices.Sorted(maps.Keys(roots)) {
		w := &w74Walk{want: want, seen: map[string]bool{}, found: found}
		w.visit(reflect.ValueOf(roots[name]), name)
	}
	return found
}

func w74Only[T any](t *testing.T, c *core, owner *T, holders ...string) {
	t.Helper()
	if owner == nil {
		t.Fatal("the owner never built it")
	}
	found := w74Holders(reflect.TypeFor[*T](), map[string]any{
		"core": c, "api": &c.api.runtime, "events": &c.events, "supervisor": c.sup.w, "observe": c.lcObs.peers, "send": c.lcSend.send, "run": c.lcRun.peers, "sweep": &c.livesweep, "poll": &c.lcPoll, "pending": &c.pending, "runners": &c.run,
	})
	mine := found[reflect.ValueOf(owner).Pointer()]
	for at, paths := range found {
		if at != reflect.ValueOf(owner).Pointer() {
			t.Errorf("a second instance is held by %v", paths)
		}
	}
	for _, h := range holders {
		if !slices.ContainsFunc(mine, func(p string) bool { return strings.HasPrefix(p, h) }) {
			t.Errorf("%s does not hold the one instance; it is held by\n%s", h, strings.Join(mine, "\n"))
		}
	}
}

func TestTheWholeCoreSharesOneKeepWarmService(t *testing.T) {
	c := shadowCore(t, nil)
	w74Only[keepwarm.Service](t, c, c.lcTurn.keepWarm, "observe.keepWarm", "send")
}

func TestTheWholeCoreSharesOneJudge(t *testing.T) {
	c := shadowCore(t, nil)
	w74Only[judge.Service](t, c, c.lcPoll.judge, "api.BotsRuntime.Jev", "poll.", "runners.", "pending.")
}

func TestTheWholeCoreSharesOneSetOfBackgroundCounts(t *testing.T) {
	c := shadowCore(t, nil)
	w74Only[lcaux.BackgroundCounts](t, c, c.bgCounts, "api.Relay", "observe.background", "events.", "sweep.")
	c.bgCounts.Record("w74-run", 3)
	if n, ok := c.sup.w.Account.BackgroundJobsKnown("w74-run"); !ok || n != 3 {
		t.Errorf("the supervisor counts %d %v, want the 3 recorded in the one set", n, ok)
	}
	if n, ok := c.api.relay.deps.Background.Known("w74-run"); !ok || n != 3 {
		t.Errorf("the relay counts %d %v, want the 3 recorded in the one set", n, ok)
	}
}

func TestTheWholeCoreSharesOneQuotaStore(t *testing.T) {
	c := shadowCore(t, nil)
	w74Only[quota.Store](t, c, c.run.quotaStore, "api.", "observe.quotas", "runners.quotaStore")
	c.run.quotaStore.Set("local", "codex", quota.Quota{UpdatedAt: quota.NowString(), SevenDay: &quota.Window{UsedPct: 73}})
	if got, ok := c.api.relay.cluster.deps.Quotas.Get("codex"); !ok || got.SevenDay == nil || got.SevenDay.UsedPct != 73 {
		t.Errorf("the relay reads %+v %v", got, ok)
	}
}

func TestTheWholeCoreSharesOneCodexAsyncObserver(t *testing.T) {
	c := shadowCore(t, nil)
	w74Only[codexasync.Observer](t, c, c.pending.codexAsync, "api.BotsRuntime.CodexAsync", "observe.blocked", "events.in.CodexQuestions", "pending.codexAsync")
}
