package probews

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func newReg() (*Registry, *portstest.FakeClock, *portstest.FakeLocalFS) {
	clock := portstest.NewFakeClock(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli())
	files := portstest.NewFakeLocalFS(nil)
	return New(clock, files), clock, files
}

func TestARegisteredWorkspaceIsAProbeOnlyForItsOwnSocketAndALittlePastItsEnd(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newReg()
	a, b := "/tmp/probe-a.sock", "/tmp/probe-b.sock"
	if r.IsProbe(a, "w1") {
		t.Fatal("unregistered")
	}
	release := r.Register(ctx, a, "w1")
	if !r.IsProbe(a, "w1") {
		t.Fatal("registered")
	}
	if r.IsProbe(b, "w1") {
		t.Fatal("別的 session 的同號 workspace 不是探測")
	}
	if r.IsProbe(a, "w2") {
		t.Fatal("w2")
	}
	release()
	if !r.IsProbe(a, "w1") {
		t.Fatal("剛結束：agent 退出的事件還會晚幾秒到")
	}
	if r.isProbeAt(a, "w1", r.clock.MonoNow()+ports.MonoTime(Grace+time.Second)) {
		t.Fatal("過了寬限就不算")
	}
	_ = r.Register(ctx, a, "w3")
}

func TestLeftoversAreTheRegisteredUnclosedIDsOfThatSocketAndNotTheRunningOnes(t *testing.T) {
	ctx := context.Background()
	r, _, _ := newReg()
	a, b := "/tmp/probe-lo-a.sock", "/tmp/probe-lo-b.sock"
	if len(r.Leftovers(a)) != 0 {
		t.Fatal("沒登記過的 workspace（不管叫什麼名字）不是殘留")
	}
	first := r.Register(ctx, a, "w10")
	_ = r.Register(ctx, b, "w10")
	if len(r.Leftovers(a)) != 0 {
		t.Fatal("還在跑的不算殘留")
	}
	if !r.IsOurs(a, "w10") {
		t.Fatal("ours")
	}
	first()
	if !reflect.DeepEqual(r.Leftovers(a), []string{"w10"}) {
		t.Fatal("跑完但沒確認關掉＝殘留", r.Leftovers(a))
	}
	if len(r.Leftovers(b)) != 0 {
		t.Fatal("別的 session 同號的不受影響")
	}
	r.Closed(ctx, a, "w10")
	if len(r.Leftovers(a)) != 0 {
		t.Fatal("確認關掉就撤掉")
	}
	if r.IsOurs(a, "w11") {
		t.Fatal("同一個 session 上沒登記的不是")
	}
}

func TestTheUnclosedSetSurvivesARestartThroughTheFile(t *testing.T) {
	ctx := context.Background()
	_, _, files := newReg()
	files.Mkdir("/data")
	path := "/data/" + FileName
	set := map[Key]struct{}{{"/tmp/s.sock", "w3"}: {}, {"/tmp/t.sock", "w3"}: {}}
	saveTo(ctx, files, path, set)
	if got := loadFrom(ctx, files, path); !reflect.DeepEqual(got, set) {
		t.Fatal(got)
	}
	files.SetData(path, []byte("not json"))
	if len(loadFrom(ctx, files, path)) != 0 {
		t.Fatal("壞檔當空的")
	}
}

func TestInitLoadsLastRunsUnclosedAndRegistrationsPersist(t *testing.T) {
	ctx := context.Background()
	r, clock, files := newReg()
	files.Mkdir("/data")
	saveTo(ctx, files, "/data/"+FileName, map[Key]struct{}{{"/s", "old"}: {}})
	r.Init(ctx, "/data")
	if !reflect.DeepEqual(r.Leftovers("/s"), []string{"old"}) {
		t.Fatal("上一輪沒確認關掉的載回來")
	}
	_ = r.Register(ctx, "/s", "new")
	if got := loadFrom(ctx, files, "/data/"+FileName); len(got) != 2 {
		t.Fatal(got)
	}
	r2 := New(clock, files)
	r2.Init(ctx, "/data")
	if !reflect.DeepEqual(r2.Leftovers("/s"), []string{"new", "old"}) {
		t.Fatal(r2.Leftovers("/s"))
	}
}
