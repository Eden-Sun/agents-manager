//go:build windows

package winbg

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStopReachesTheInstanceThatClaimedTheDirectory(t *testing.T) {
	dir := t.TempDir()
	if running, err := Stop(dir, time.Second); running || err != nil {
		t.Fatalf("nothing claimed: %v %v", running, err)
	}
	asked := make(chan struct{})
	release := make(chan func(), 1)
	r, err := Claim(dir, true, func() {
		close(asked)
		go (<-release)()
	})
	if err != nil {
		t.Fatal(err)
	}
	release <- r
	if running, background, err := Running(dir); !running || !background || err != nil {
		t.Fatalf("claimed: %v %v %v", running, background, err)
	}
	if running, _, _ := Running(t.TempDir()); running {
		t.Fatal("another directory must not look claimed")
	}
	if running, err := Stop(dir, 10*time.Second); !running || err != nil {
		t.Fatalf("stop: %v %v", running, err)
	}
	<-asked
}

func TestRotateKeepsTheLogBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	writer, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.WriteString("0123456789")
	if err := rotate(path, 4); err != nil {
		t.Fatal(err)
	}
	writer.WriteString("ab")
	now, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if string(now) != "ab" || string(old) != "0123456789" {
		t.Fatalf("log %q, previous %q", now, old)
	}
}
