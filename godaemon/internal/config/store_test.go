package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func tomlRender(_ []byte, next config.Config) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(next); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func openStore(t *testing.T, path string) *config.Store {
	t.Helper()
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New(), tomlRender)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return s
}

func scratch(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "config.toml")
}

func TestOpenShadowStoreRefusesLivePath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home")
	}
	live := filepath.Join(home, ".config", "agents-manager", "config.toml")
	_, err = config.OpenShadowStore(context.Background(), live, localfs.New(), tomlRender)
	if !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath, got %v", err)
	}
}

func TestUpdatePersistsEditAndMissingFileStartsFromDefaults(t *testing.T) {
	path := scratch(t)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Server.HerdrSession = "shadow"
		return nil
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	reread := openStore(t, path)
	got, err := reread.Get()
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.HerdrSession != "shadow" || got.Judge.Model != config.DefaultConfig().Judge.Model {
		t.Fatalf("persisted = %+v", got.Server)
	}
}

func TestNoopUpdateLeavesFileByteIdentical(t *testing.T) {
	path := scratch(t)
	if err := os.WriteFile(path, []byte("[server]\nlisten = '127.0.0.1:9'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatalf("noop rewrote the file:\n%s", after)
	}
}

func TestWriteKeepsExistingPermissions(t *testing.T) {
	path := scratch(t)
	if err := os.WriteFile(path, []byte(""), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Server.HerdrSession = "p"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, want 0640", info.Mode().Perm())
	}
}

func TestExternalWriteInRaceWindowIsConflictAndLosesNothing(t *testing.T) {
	path := scratch(t)
	writer := openStore(t, path)
	if err := writer.Update(context.Background(), func(c *config.Config) error {
		c.Server.Listen = "127.0.0.1:1"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	racer := openStore(t, path)
	racer.SetBeforeCommitForTest(func() {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("hook read: %v", err)
			return
		}
		cfg, err := config.Parse(raw)
		if err != nil {
			t.Errorf("hook parse: %v", err)
			return
		}
		cfg.Claude.ExcludeDynamicSystemPrompt = false
		text, err := tomlRender(raw, cfg)
		if err != nil {
			t.Errorf("hook render: %v", err)
			return
		}
		if err := os.WriteFile(path, text, 0o600); err != nil {
			t.Errorf("hook write: %v", err)
		}
	})
	err := racer.Update(context.Background(), func(c *config.Config) error {
		c.Judge.Model = "m2"
		return nil
	})
	if !errors.Is(err, config.ErrConfigChangedOnDisk) {
		t.Fatalf("want ErrConfigChangedOnDisk, got %v", err)
	}
	racer.SetBeforeCommitForTest(nil)
	if err := racer.Update(context.Background(), func(c *config.Config) error {
		c.Judge.Model = "m2"
		return nil
	}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	got, err := openStore(t, path).Get()
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Listen != "127.0.0.1:1" || got.Claude.ExcludeDynamicSystemPrompt || got.Judge.Model != "m2" {
		t.Fatalf("lost a write: %+v", got)
	}
}

func TestConcurrentWritersToDifferentSectionsNeitherLosesData(t *testing.T) {
	path := scratch(t)
	seed := openStore(t, path)
	if err := seed.Update(context.Background(), func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	a := openStore(t, path)
	b := openStore(t, path)
	const rounds = 20
	var wg sync.WaitGroup
	var mu sync.Mutex
	conflicts := 0
	run := func(s *config.Store, edit func(*config.Config)) {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			for attempt := 0; ; attempt++ {
				err := s.Update(context.Background(), func(c *config.Config) error {
					edit(c)
					return nil
				})
				if err == nil {
					break
				}
				if !errors.Is(err, config.ErrConfigChangedOnDisk) || attempt > 200 {
					t.Errorf("update: %v", err)
					return
				}
				mu.Lock()
				conflicts++
				mu.Unlock()
			}
		}
	}
	wg.Add(2)
	go run(a, func(c *config.Config) { c.Server.Listen = "127.0.0.1:2" })
	go run(b, func(c *config.Config) { c.Judge.Model = "m-b" })
	wg.Wait()
	got, err := openStore(t, path).Get()
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Listen != "127.0.0.1:2" || got.Judge.Model != "m-b" {
		t.Fatalf("data lost: %+v", got)
	}
	t.Logf("409 retries observed: %d", conflicts)
}
