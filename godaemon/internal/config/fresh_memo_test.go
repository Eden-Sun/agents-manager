package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestFreshReusesTheParsedConfigWhileTheBytesAreUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nlisten = '127.0.0.1:9'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	memo := s.memo
	if memo == nil {
		t.Fatal("fresh did not keep its parsed config; every hook re-parses config.toml")
	}
	second, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if s.memo != memo {
		t.Fatal("fresh re-parsed config.toml although its bytes did not change")
	}
	if !Equal(first, second) {
		t.Fatal("memoized config differs from the parsed one")
	}
	second.Server.HerdrSession = "mutated by caller"
	third, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if third.Server.HerdrSession == "mutated by caller" {
		t.Fatal("caller mutation leaked into the memoized config")
	}
}
