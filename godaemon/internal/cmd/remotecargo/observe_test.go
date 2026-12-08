//go:build unix

package remotecargo

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestLiveRunIsListedAndGoneAfterClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var w bytes.Buffer
	g := startRun(&w, dir, "abc123", []string{"check", "--workspace"})
	if g == nil {
		t.Fatal("run must register")
	}
	g.runningOn("local")
	runs := listRuns(dir)
	if len(runs) != 1 || runs[0].CallID != "abc123" || runs[0].Target == nil || *runs[0].Target != "local" || runs[0].Purpose != "check --workspace" {
		t.Fatalf("runs = %+v", runs)
	}
	g.close()
	if left := listRuns(dir); len(left) != 0 {
		t.Fatalf("closed run still listed: %+v", left)
	}
}

func TestUnlockedLeftoverIsRemovedAndNotListed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runsPath := filepath.Join(dir, runsDir)
	if err := os.MkdirAll(runsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(runsPath, "dead1.json")
	if err := os.WriteFile(leftover, []byte(`{"call_id":"dead1","purpose":"x","since":"2026-01-01T00:00:00.000Z","target":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := listRuns(dir); len(got) != 0 {
		t.Fatalf("leftover must not be listed: %+v", got)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover must be removed, stat err = %v", err)
	}
}

func TestBadCallIDDoesNotRegister(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var w bytes.Buffer
	for _, id := range []string{"", "../x", "a b"} {
		if g := startRun(&w, dir, id, nil); g != nil {
			t.Fatalf("call id %q must not register", id)
		}
	}
	if g := startRun(&w, "", "abc", nil); g != nil {
		t.Fatal("no data dir must not register")
	}
}

func TestEventLineRecordsAndRotates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var w bytes.Buffer
	ev := remoteEvent{Ts: "2026-12-07T00:00:00.000Z", CallID: "c1", Host: "h", Phase: "final", Outcome: "shared"}
	if got := recordEvent(&w, dir, ev); got != recordedOK {
		t.Fatalf("record = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(dir, eventFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") || !strings.Contains(string(raw), `"bot_id":null`) || !strings.Contains(string(raw), `"shared_wait_secs":null`) {
		t.Fatalf("line = %s", raw)
	}
	big := ev
	big.CallID = strings.Repeat("x", 600)
	if got := recordEvent(&w, dir, big); got != recordLineTooLong {
		t.Fatalf("oversized line = %v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, eventFile), make([]byte, eventMaxBytes-10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := recordEvent(&w, dir, ev); got != recordedOK {
		t.Fatalf("record after fill = %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, eventFile+".1")); err != nil {
		t.Fatalf("full file must rotate to .1: %v", err)
	}
}

func TestEventLockContentionIsSkippedWithoutFailing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock, err := os.OpenFile(filepath.Join(dir, eventLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	if got := recordEvent(&w, dir, remoteEvent{CallID: "c", Host: "h", Phase: "final", Outcome: "shared"}); got != recordLockBusy {
		t.Fatalf("contended = %v", got)
	}
	if !strings.Contains(w.String(), "事件鎖忙") {
		t.Fatalf("warning = %q", w.String())
	}
}

func TestHealthRecordsReadBackPerTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reason := "ssh 回 255"
	if err := recordHealth(dir, health{Reachable: false, CheckedAt: nowTimestamp(), Target: "u@h:22", Reason: &reason}); err != nil {
		t.Fatal(err)
	}
	h, ok := readHealth(dir, "u@h:22")
	if !ok || h.Reachable || h.Reason == nil || *h.Reason != reason {
		t.Fatalf("health = %+v ok=%v", h, ok)
	}
	if _, ok := readHealth(dir, "other:22"); ok {
		t.Fatal("other target must not read this record")
	}
}
