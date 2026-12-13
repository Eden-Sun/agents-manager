package muse

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func strPtr(s string) *string { return &s }

func TestAutoStopDueBeforeAtAfter(t *testing.T) {
	at, ok := ParseStopAt("2026-12-16T15:59:00+08:00")
	if !ok {
		t.Fatal("default stop_at must parse")
	}
	cfg := ports.MuseAPIConfig{Enabled: true, AutoStop: true, StopAt: "2026-12-16T15:59:00+08:00"}
	if due, _, _ := AutoStopDue(cfg, at.Add(-time.Second)); due {
		t.Fatal("before deadline must not be due")
	}
	if due, _, _ := AutoStopDue(cfg, at); !due {
		t.Fatal("at deadline must be due")
	}
	if due, _, _ := AutoStopDue(cfg, at.Add(time.Hour)); !due {
		t.Fatal("after deadline must be due")
	}
}

func TestAutoStopDueUntickAndEmptyStopAt(t *testing.T) {
	at, _ := ParseStopAt(ports.MuseAPIStopAtDefault)
	off := ports.MuseAPIConfig{AutoStop: false, StopAt: ports.MuseAPIStopAtDefault}
	if due, _, _ := AutoStopDue(off, at.Add(time.Hour)); due {
		t.Fatal("unticked auto_stop must never be due")
	}
	empty := ports.MuseAPIConfig{AutoStop: true}
	if due, _, atText := AutoStopDue(empty, at); !due || atText != ports.MuseAPIStopAtDefault {
		t.Fatalf("empty stop_at must fall back to default, due=%v at=%q", due, atText)
	}
	bad := ports.MuseAPIConfig{AutoStop: true, StopAt: "not-a-time"}
	if due, _, atText := AutoStopDue(bad, at.Add(time.Hour)); !due || atText != ports.MuseAPIStopAtDefault {
		t.Fatalf("unparseable stop_at must fall back to the default deadline, due=%v at=%q", due, atText)
	}
	if due, _, _ := AutoStopDue(bad, at.Add(-time.Hour)); due {
		t.Fatal("before the default deadline must not be due")
	}
}

func TestParseStopAtTimeZone(t *testing.T) {
	plus8, ok := ParseStopAt("2026-12-16T15:59:00+08:00")
	if !ok {
		t.Fatal("parse +08:00")
	}
	utc, ok := ParseStopAt("2026-12-16T07:59:00Z")
	if !ok {
		t.Fatal("parse Z")
	}
	if !plus8.Equal(utc) {
		t.Fatalf("same instant expected: %v vs %v", plus8, utc)
	}
	if _, ok := ParseStopAt(""); ok {
		t.Fatal("empty must not parse")
	}
}

func TestForbiddenMetaModel(t *testing.T) {
	cases := []struct {
		kind, model string
		want        bool
	}{
		{"claude", "muse-ember-1.1-api", true},
		{"muse-claude", "muse-ember-1.1-api", false},
		{"muse-claude", "muse-wonder-1.0-api", true},
		{"muse-claude", "muse-ember-1.1", true},
		{"muse-claude", "sonnet", false},
		{"claude", "muse-wonder-1.0-api", true},
		{"claude", "muse-wonder-1.0", true},
		{"claude", "muse-ember-1.1", true},
		{"claude", "sonnet", false},
		{"claude", "opus", false},
		{"claude", "MUSE-WONDER-1.0-API", true},
		{"muse", "muse-ember-1.1-api", false},
		{"muse", "muse-wonder-1.0-api", true},
		{"muse", "muse-ember-1.1", false},
		{"muse", "muse-wonder-1.0", false},
		{"codex", "muse-wonder-1.0-api", false},
		{"claude", "", false},
	}
	for _, c := range cases {
		if got := ForbiddenMetaModel(c.kind, c.model); got != c.want {
			t.Errorf("ForbiddenMetaModel(%q,%q) = %v, want %v", c.kind, c.model, got, c.want)
		}
	}
}

func TestLaunchedMetaAPI(t *testing.T) {
	alias := APIModelID
	real := APIModelRealID
	planModel := "muse-wonder-1.1"
	runtime := func(s string) *string { return &s }
	cases := []struct {
		name  string
		kind  string
		model *string
		run   *string
		stale bool
		want  bool
	}{
		{"alias model counts", Kind, &alias, nil, false, true},
		{"set to real without restart, launched ember", Kind, &real, runtime(APIModelRealID), true, true},
		{"plan ember not stale", Kind, &real, runtime(APIModelRealID), false, false},
		{"plan ember switched runtime only", Kind, &real, runtime(APIModelRealID), false, false},
		{"set without restart but runtime switched away", Kind, &planModel, runtime("muse-wonder-1.1"), true, false},
		{"no runtime yet, model alias missing", Kind, &real, nil, true, false},
		{"muse-claude alias model", "muse-claude", &alias, nil, false, true},
		{"native claude alias model", "claude", &alias, nil, false, false},
		{"muse-claude launched ember stale", "muse-claude", &real, runtime(APIModelRealID), true, true},
		{"muse-claude plan ember not stale", "muse-claude", &real, runtime(APIModelRealID), false, false},
	}
	for _, c := range cases {
		if got := LaunchedMetaAPI(c.kind, c.model, c.run, c.stale); got != c.want {
			t.Errorf("%s: LaunchedMetaAPI = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSwitchedMetaModel(t *testing.T) {
	ember := APIModelID
	run := func(id string) *string { return &id }
	if _, ok := SwitchedMetaModel("muse-claude", &ember, run("muse-ember-1.1")); ok {
		t.Fatal("ember runtime must pass")
	}
	if _, ok := SwitchedMetaModel("muse-claude", &ember, run("Muse-Ember-1.1")); ok {
		t.Fatal("case-insensitive ember must pass")
	}
	if _, ok := SwitchedMetaModel("muse-claude", &ember, nil); ok {
		t.Fatal("unknown runtime must pass (no evidence yet)")
	}
	if got, ok := SwitchedMetaModel("muse-claude", &ember, run("claude-opus-4-8")); !ok || got != "claude-opus-4-8" {
		t.Fatalf("/model switch must be detected, got %q %v", got, ok)
	}
	if _, ok := SwitchedMetaModel("muse-claude", &ember, run("muse-wonder-1.0")); !ok {
		t.Fatal("switch to another meta model must be detected")
	}
	plan := "sonnet"
	if _, ok := SwitchedMetaModel("claude", &plan, run("claude-opus-4-8")); ok {
		t.Fatal("plan bots switching models must pass")
	}
}

func TestIsMetaAPIBot(t *testing.T) {
	ember := APIModelID
	if !IsMetaAPIBot(Kind, &ember) {
		t.Fatal("muse kind + ember api model is a meta bot")
	}
	plan := "muse-ember-1.1"
	if IsMetaAPIBot(Kind, &plan) {
		t.Fatal("plan muse model must not be a meta bot")
	}
	if !IsMetaAPIBot("muse-claude", &ember) {
		t.Fatal("muse-claude kind + ember api model is a meta bot")
	}
	if IsMetaAPIBot("claude", &ember) {
		t.Fatal("native claude + ember api model is not a meta bot (refused at start)")
	}
	if IsMetaAPIBot("muse-claude", &plan) {
		t.Fatal("muse-claude kind + real ember id is not the meta alias")
	}
	if IsMetaAPIBot(Kind, nil) {
		t.Fatal("nil model must not be a meta bot")
	}
	_ = strPtr
}

func TestRunOnMetaAPI(t *testing.T) {
	alias := APIModelID
	plan := APIModelRealID
	wonder := "muse-wonder-1.1"
	empty := ""
	cases := []struct {
		name    string
		kind    string
		model   *string
		launch  *string
		runtime *string
		stale   bool
		want    bool
	}{
		{"plan launch, api change pending restart", Kind, &alias, &plan, strPtr(plan), true, false},
		{"plan launch, other plan model pending restart", Kind, &wonder, &plan, strPtr(plan), true, false},
		{"api launch, plan change pending restart", Kind, &plan, &alias, strPtr(plan), true, true},
		{"api launch, unchanged", Kind, &alias, &alias, strPtr(plan), false, true},
		{"launched without a model", Kind, &alias, &empty, strPtr(plan), true, false},
		{"muse-claude api launch", "muse-claude", &alias, &alias, strPtr(plan), false, true},
		{"codex never meta", "codex", &alias, &alias, nil, false, false},
		{"unrecorded pre-split claude api run, unchanged", "claude", &alias, nil, strPtr(plan), false, true},
		{"unrecorded pre-split claude api run, no launch rev", "claude", &alias, nil, nil, false, true},
		{"unrecorded native claude plan run", "claude", strPtr("opus"), nil, strPtr("claude-opus-4-8"), false, false},
		{"unrecorded muse api run, unchanged", Kind, &alias, nil, strPtr(plan), false, true},
		{"unrecorded api change pending restart keeps the old answer", Kind, &alias, nil, strPtr(plan), true, true},
		{"unrecorded plan change pending restart keeps the old answer", Kind, &plan, nil, strPtr(plan), true, true},
		{"unrecorded plan run, unchanged", Kind, &plan, nil, strPtr(plan), false, false},
	}
	for _, c := range cases {
		if got := RunOnMetaAPI(c.kind, c.model, c.launch, c.runtime, c.stale); got != c.want {
			t.Errorf("%s: RunOnMetaAPI = %v, want %v", c.name, got, c.want)
		}
	}
}
