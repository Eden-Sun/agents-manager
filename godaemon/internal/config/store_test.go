package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const seedText = "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\n\n[judge]\nmodel = 'x'  # not ours\n"

func scratch(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func openStore(t *testing.T, path string) *config.Store {
	t.Helper()
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return s
}

func setHerdr(v string) func(*config.Config) error {
	return func(c *config.Config) error {
		c.Server.HerdrSession = v
		return nil
	}
}

func TestOpenShadowStoreRefusesLivePath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home")
	}
	live := filepath.Join(home, ".config", "agents-manager", "config.toml")
	_, err = config.OpenShadowStore(context.Background(), live, localfs.New())
	if !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath, got %v", err)
	}
}

func TestUpdateEditsOwnedValueAndKeepsCommentsAndUnownedSections(t *testing.T) {
	path := scratch(t, seedText)
	if err := openStore(t, path).Update(context.Background(), setHerdr("shadow")); err != nil {
		t.Fatalf("update: %v", err)
	}
	raw, _ := os.ReadFile(path)
	want := "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"shadow\"\n\n[judge]\nmodel = 'x'  # not ours\n"
	if string(raw) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", raw, want)
	}
}

func TestMissingFileIsRefusedBecauseRustWouldWriteAWholeDefaultFile(t *testing.T) {
	path := scratch(t, "")
	err := openStore(t, path).Update(context.Background(), setHerdr("x"))
	if !errors.Is(err, config.ErrUnportedRewrite) {
		t.Fatalf("want ErrUnportedRewrite, got %v", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("refused write must not create the file")
	}
}

func TestUnparseableFileIsRefusedAndUntouched(t *testing.T) {
	bad := "[server\nlisten = 'x'\n"
	path := scratch(t, bad)
	if _, err := config.OpenShadowStore(context.Background(), path, localfs.New()); err == nil {
		t.Fatal("want open error")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != bad {
		t.Fatalf("file changed: %q", raw)
	}
}

func TestNoopUpdateLeavesFileByteIdentical(t *testing.T) {
	path := scratch(t, seedText)
	before, _ := os.ReadFile(path)
	if err := openStore(t, path).Update(context.Background(), func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatalf("noop rewrote the file:\n%s", after)
	}
}

func TestWriteKeepsExistingPermissions(t *testing.T) {
	path := scratch(t, seedText)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := openStore(t, path).Update(context.Background(), setHerdr("p")); err != nil {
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

func externalWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExternalWriteInRaceWindowIsConflictAndLosesNothing(t *testing.T) {
	path := scratch(t, seedText)
	racer := openStore(t, path)
	racer.SetBeforeCommitForTest(func() {
		externalWrite(t, path, "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"other\"\n\n[judge]\nmodel = 'x'  # not ours\n")
	})
	err := racer.Update(context.Background(), func(c *config.Config) error {
		c.Server.Listen = "127.0.0.1:1"
		return nil
	})
	if !errors.Is(err, config.ErrConfigChangedOnDisk) {
		t.Fatalf("want ErrConfigChangedOnDisk, got %v", err)
	}
	racer.SetBeforeCommitForTest(nil)
	if err := racer.Update(context.Background(), func(c *config.Config) error {
		c.Server.Listen = "127.0.0.1:1"
		return nil
	}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	got, err := openStore(t, path).Get()
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Listen != "127.0.0.1:1" || got.Server.HerdrSession != "other" {
		t.Fatalf("lost a write: %+v", got.Server)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "# mine") || !strings.Contains(string(raw), "model = 'x'  # not ours") {
		t.Fatalf("comments lost:\n%s", raw)
	}
}

func TestConcurrentWritersToDifferentFieldsNeitherLosesData(t *testing.T) {
	path := scratch(t, seedText)
	a := openStore(t, path)
	b := openStore(t, path)
	const rounds = 20
	var wg sync.WaitGroup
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
			}
		}
	}
	wg.Add(2)
	go run(a, func(c *config.Config) { c.Server.Listen = "127.0.0.1:2" })
	go run(b, func(c *config.Config) { c.Server.HerdrSession = "m-b" })
	wg.Wait()
	got, err := openStore(t, path).Get()
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Listen != "127.0.0.1:2" || got.Server.HerdrSession != "m-b" {
		t.Fatalf("data lost: %+v", got.Server)
	}
}

const seedWithArrays = "# head\n[server]\nlisten = '127.0.0.1:9'\n\n[[hosts]]\nname = 'box'\nssh = 'u@b' # keep me\n\n[[identities]]\nname = 'cc1'\nkind = 'claude'\nargs = ['--x']\n\n[identities.env]\nA = '1'\n"

func TestOwnedArraysEditInPlaceAndUnownedTextSurvives(t *testing.T) {
	path := scratch(t, seedWithArrays)
	if err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Identities[0].Args = []string{"--y"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	want := "# head\n[server]\nlisten = '127.0.0.1:9'\nherdr_session = \"agents-manager\"\n\n[[hosts]]\nname = 'box'\nssh = 'u@b' # keep me\nherdr_session = \"agents-manager\"\nremote_path = \"\"\n\n[[identities]]\nname = 'cc1'\nkind = 'claude'\nargs = [\"--y\"]\n\n[identities.env]\nA = '1'\n"
	if string(raw) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", raw, want)
	}
}

func TestReorderedArrayOfTablesIsRefused(t *testing.T) {
	path := scratch(t, "[[hosts]]\nname = 'a'\nssh = 'x'\n[[hosts]]\nname = 'b'\nssh = 'y'\n")
	err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Hosts[0], c.Hosts[1] = c.Hosts[1], c.Hosts[0]
		return nil
	})
	if !errors.Is(err, config.ErrUnportedRewrite) {
		t.Fatalf("want refusal, got %v", err)
	}
}
