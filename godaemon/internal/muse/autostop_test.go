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
	if due, _, _ := AutoStopDue(bad, at.Add(time.Hour)); due {
		t.Fatal("unparseable stop_at must not be due")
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
		{"claude", "muse-ember-1.1-api", false},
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

func TestSwitchedMetaModel(t *testing.T) {
	ember := APIModelID
	run := func(id string) *string { return &id }
	if _, ok := SwitchedMetaModel("claude", &ember, run("muse-ember-1.1")); ok {
		t.Fatal("ember runtime must pass")
	}
	if _, ok := SwitchedMetaModel("claude", &ember, run("Muse-Ember-1.1")); ok {
		t.Fatal("case-insensitive ember must pass")
	}
	if _, ok := SwitchedMetaModel("claude", &ember, nil); ok {
		t.Fatal("unknown runtime must pass (no evidence yet)")
	}
	if got, ok := SwitchedMetaModel("claude", &ember, run("claude-opus-4-8")); !ok || got != "claude-opus-4-8" {
		t.Fatalf("/model switch must be detected, got %q %v", got, ok)
	}
	if _, ok := SwitchedMetaModel("claude", &ember, run("muse-wonder-1.0")); !ok {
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
	if !IsMetaAPIBot("claude", &ember) {
		t.Fatal("claude kind + ember api model is a meta bot")
	}
	if IsMetaAPIBot("claude", &plan) {
		t.Fatal("claude kind + real ember id is not the meta alias")
	}
	if IsMetaAPIBot(Kind, nil) {
		t.Fatal("nil model must not be a meta bot")
	}
	_ = strPtr
}
