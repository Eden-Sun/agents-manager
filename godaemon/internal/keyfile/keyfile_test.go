package keyfile

import (
	"context"
	"io/fs"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

var _ runaux.ClaudeKeySource = Store{}

const fixtureKey = "fixture-not-a-real-key"

func store(t *testing.T) (Store, *portstest.FakeLocalFS, *portstest.CallLog) {
	t.Helper()
	log := portstest.NewCallLog()
	files := portstest.NewFakeLocalFS(log)
	return Store{Files: files, Config: portstest.NewFakeConfigReader(ports.ConfigSnapshot{})}, files, log
}

func TestReadKeyTrimsOwnerOnlyFile(t *testing.T) {
	s, files, _ := store(t)
	files.Seed("/k/anthropic-api-key", []byte(fixtureKey+"\n"), 0o600)
	got, err := s.ReadKey(context.Background(), "/k/anthropic-api-key")
	if err != nil || got != fixtureKey {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestReadKeyExpandsHome(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	s, files, _ := store(t)
	files.Seed("/home/tester/.config/agents-manager/anthropic-api-key", []byte(fixtureKey), 0o600)
	got, err := s.ReadKey(context.Background(), "~/.config/agents-manager/anthropic-api-key")
	if err != nil || got != fixtureKey {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestReadKeyRefusesGroupOrOtherReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits")
	}
	for _, mode := range []fs.FileMode{0o640, 0o604, 0o644} {
		s, files, _ := store(t)
		files.Seed("/k/key", []byte(fixtureKey), mode)
		_, err := s.ReadKey(context.Background(), "/k/key")
		if err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("mode %o: err %v", mode, err)
		}
		if strings.Contains(err.Error(), fixtureKey) {
			t.Fatalf("mode %o: error leaks key", mode)
		}
	}
}

func TestReadKeyRejectsEmptyAndMissing(t *testing.T) {
	s, files, _ := store(t)
	files.Seed("/k/empty", []byte(" \n"), 0o600)
	if _, err := s.ReadKey(context.Background(), "/k/empty"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty: %v", err)
	}
	if _, err := s.ReadKey(context.Background(), "/k/missing"); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.ReadKey(context.Background(), ""); err == nil {
		t.Fatal("empty path must fail")
	}
}

func TestClaudeKeyFileComesFromConfigSnapshot(t *testing.T) {
	s := Store{Config: portstest.NewFakeConfigReader(ports.ConfigSnapshot{ClaudeAPI: ports.ClaudeAPIConfig{KeyFile: "/custom/key"}})}
	if got := s.ClaudeKeyFile(context.Background()); got != "/custom/key" {
		t.Fatalf("got %q", got)
	}
}

func TestReadKeyRefusesOversizedFileInsteadOfTruncating(t *testing.T) {
	s, files, _ := store(t)
	files.Seed("/k/big", []byte(strings.Repeat("a", maxKeyBytes+1)), 0o600)
	if _, err := s.ReadKey(context.Background(), "/k/big"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized: %v", err)
	}
}

func TestReadKeyAcceptsExactlyMaxBytes(t *testing.T) {
	s, files, _ := store(t)
	files.Seed("/k/max", []byte(strings.Repeat("a", maxKeyBytes)), 0o600)
	got, err := s.ReadKey(context.Background(), "/k/max")
	if err != nil || len(got) != maxKeyBytes {
		t.Fatalf("max size: len %d err %v", len(got), err)
	}
}

func TestReadKeyOpensOnceAndChecksPermissionsOnThatHandle(t *testing.T) {
	s, files, log := store(t)
	files.Seed("/k/key", []byte(fixtureKey), 0o600)
	if _, err := s.ReadKey(context.Background(), "/k/key"); err != nil {
		t.Fatal(err)
	}
	var opens, path, stats int
	for _, e := range log.Snapshot() {
		switch e.Method {
		case "open_follow":
			opens++
		case "stat", "lstat", "stat_identity", "read_file":
			path++
		case "handle_stat":
			stats++
		}
	}
	if opens != 1 || path != 0 || stats != 1 {
		t.Fatalf("opens=%d path_ops=%d handle_stats=%d; want 1,0,1", opens, path, stats)
	}
}
