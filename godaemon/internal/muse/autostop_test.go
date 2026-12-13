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
		{"claude alias model", "claude", &alias, nil, false, false},
	}
	for _, c := range cases {
		if got := LaunchedMetaAPI(c.kind, c.model, c.run, c.stale); got != c.want {
			t.Errorf("%s: LaunchedMetaAPI = %v, want %v", c.name, got, c.want)
		}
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
	if IsMetaAPIBot("claude", &ember) {
		t.Fatal("PR-A: claude kind is not meta yet")
	}
	if IsMetaAPIBot(Kind, nil) {
		t.Fatal("nil model must not be a meta bot")
	}
	_ = strPtr
}
