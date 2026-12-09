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

func store(t *testing.T) (Store, *portstest.FakeLocalFS) {
	t.Helper()
	files := portstest.NewFakeLocalFS(portstest.NewCallLog())
	return Store{Files: files, Config: portstest.NewFakeConfigReader(ports.ConfigSnapshot{})}, files
}

func TestReadKeyTrimsOwnerOnlyFile(t *testing.T) {
	s, files := store(t)
	files.Seed("/k/anthropic-api-key", []byte(fixtureKey+"\n"), 0o600)
	got, err := s.ReadKey(context.Background(), "/k/anthropic-api-key")
	if err != nil || got != fixtureKey {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestReadKeyExpandsHome(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	s, files := store(t)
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
		s, files := store(t)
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
	s, files := store(t)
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
