//go:build unix

package promote

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pr5DestDir(r *rig) string {
	return filepath.Dir(r.dest())
}

func pr5NothingMoved(t *testing.T, r *rig, intentBegan *bool) {
	t.Helper()
	if pr2Exists(r.dest()) {
		t.Fatal("dest transcript must not be created when the write gate refuses")
	}
	if _, err := os.Stat(pr5DestDir(r)); !os.IsNotExist(err) {
		t.Fatalf("dest dir must not be created when the write gate refuses, stat err = %v", err)
	}
	if intentBegan != nil && *intentBegan {
		t.Fatal("no intent may be begun when the write gate refuses")
	}
	if r.f.added != nil {
		t.Fatal("no bot may be added when the write gate refuses")
	}
	if len(r.f.abandoned) != 0 || r.f.completed {
		t.Fatalf("no intent may be settled when the write gate refuses: abandoned=%v completed=%v", r.f.abandoned, r.f.completed)
	}
	if r.f.childStopped || r.f.retireCalls != 0 {
		t.Fatal("child must not move when the write gate refuses")
	}
}

func pr5WatchIntent(r *rig) *bool {
	began := false
	r.f.hits["promote_after_intent"] = func() { began = true }
	return &began
}

func TestPR5MissingWriteGateRefusesBeforeStagingOrIntent(t *testing.T) {
	r := newRig(t, true)
	began := pr5WatchIntent(r)
	r.s.Allow = nil
	_, err := r.promote(Request{})
	if err == nil || !strings.Contains(err.Error(), "no transcript write gate") {
		t.Fatalf("err = %v, want missing-gate refusal", err)
	}
	pr5NothingMoved(t, r, began)
}

func TestPR5RefusingWriteGateRefusesBeforeStagingOrIntent(t *testing.T) {
	r := newRig(t, true)
	began := pr5WatchIntent(r)
	r.s.Allow = func(string) error { return errors.New("pr5 gate says no") }
	_, err := r.promote(Request{})
	if err == nil || !strings.Contains(err.Error(), "pr5 gate says no") {
		t.Fatalf("err = %v, want gate refusal", err)
	}
	pr5NothingMoved(t, r, began)
}
