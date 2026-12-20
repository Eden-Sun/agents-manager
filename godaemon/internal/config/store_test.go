package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const seedText = "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\n\n[claude_api]\nenabled = true  # not ours\n"

func scratch(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		var err error
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "config.toml")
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
	home := fakeHome(t)
	live := filepath.Join(liveDir(home), "config.toml")
	_, err := config.OpenShadowStore(context.Background(), live, localfs.New())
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
	want := "projects = []\n# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"shadow\"\n\n[claude_api]\nenabled = true  # not ours\nkey_file = \"~/.config/agents-manager/anthropic-api-key\"\nendpoint = \"https://api.anthropic.com/v1/messages\"\ntimeout_ms = 60000\nconsole_balance_enabled = true\nconsole_balance_interval_minutes = 30\nconsole_state_file = \"~/.config/agents-manager/claude-console-state.json\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if string(raw) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", raw, want)
	}
}

func TestAMissingConfigIsCreatedInPlaceOnFirstLaunchLikeRust(t *testing.T) {
	path := scratch(t, "")
	s := openStore(t, path)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("a missing config must be written on open: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("mode = %v", info.Mode())
	}
	created, _ := os.ReadFile(path)
	got, err := config.Parse(created)
	if err != nil {
		t.Fatal(err)
	}
	if want := config.DefaultConfig(); got.Server.HerdrSession != want.Server.HerdrSession || got.Server.Listen != want.Server.Listen {
		t.Fatalf("created config is not the default:\n%s", created)
	}
	if err := s.Update(context.Background(), setHerdr("x")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `herdr_session = "x"`) {
		t.Fatalf("update after creation:\n%s", raw)
	}
}

func TestADanglingSymlinkIsNotReplacedByADefaultConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.Symlink(filepath.Join(dir, "gone.toml"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := config.OpenShadowStore(context.Background(), path, localfs.New()); err == nil {
		t.Fatal("an unresolvable symlink must be refused")
	}
	if _, err := os.Stat(filepath.Join(dir, "gone.toml")); !os.IsNotExist(err) {
		t.Fatal("the link target must not be recreated")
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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file-mode assertion; Windows uses DACLs, not mode bits")
	}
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
		externalWrite(t, path, "# mine\n[server]\nlisten = '127.0.0.1:9' # keep\nherdr_session = \"other\"\n\n[claude_api]\nenabled = true  # not ours\n")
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
	if !strings.Contains(string(raw), "# mine") || !strings.Contains(string(raw), "enabled = true  # not ours") {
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
	want := "projects = []\n# head\n[server]\nlisten = '127.0.0.1:9'\nherdr_session = \"agents-manager\"\n\n[[hosts]]\nname = 'box'\nssh = 'u@b' # keep me\nherdr_session = \"agents-manager\"\nremote_path = \"\"\n\n[[identities]]\nname = 'cc1'\nkind = 'claude'\nargs = [\"--y\"]\n\n[identities.env]\nA = '1'\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n"
	if string(raw) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", raw, want)
	}
}

func TestReorderedArrayOfTablesMovesTheBlocksWithTheirComments(t *testing.T) {
	path := scratch(t, "[[hosts]]\nname = 'a'\nssh = 'x' # a\nherdr_session = 's'\nremote_path = ''\n\n# b\n[[hosts]]\nname = 'b'\nssh = 'y'\nherdr_session = 's'\nremote_path = ''\n")
	if err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Hosts[0], c.Hosts[1] = c.Hosts[1], c.Hosts[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := "projects = []\n# b\n[[hosts]]\nname = 'b'\nssh = 'y'\nherdr_session = 's'\nremote_path = ''\n[[hosts]]\nname = 'a'\nssh = 'x' # a\nherdr_session = 's'\nremote_path = ''\n"
	if got := string(mustRead(t, path)); !strings.HasPrefix(got, want) {
		t.Fatalf("got:\n%s\nwant prefix:\n%s", got, want)
	}
}

func TestUnknownKeysAndTablesInsideOwnedSectionSurvive(t *testing.T) {
	seed := "# c\n[server]\nlisten = '127.0.0.1:9'\nfuture_key = 1 # keep\n\n[server.sub]\nq = 2\n"
	path := scratch(t, seed)
	if err := openStore(t, path).Update(context.Background(), setHerdr("shadow")); err != nil {
		t.Fatalf("update: %v", err)
	}
	raw, _ := os.ReadFile(path)
	for _, must := range []string{"# c\n", "future_key = 1 # keep\n", "[server.sub]\nq = 2\n", "herdr_session = \"shadow\""} {
		if !strings.Contains(string(raw), must) {
			t.Fatalf("lost %q:\n%s", must, raw)
		}
	}
}

func TestEditOfUnownedSectionIsRefusedAndUntouched(t *testing.T) {
	path := scratch(t, seedText)
	before, _ := os.ReadFile(path)
	err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Supervisor.NotifyIntervalSecs = 61
		return nil
	})
	if !errors.Is(err, config.ErrUnportedRewrite) {
		t.Fatalf("want ErrUnportedRewrite, got %v", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("refused edit changed the file")
	}
}

func liveDir(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Roaming", "agents-manager")
	}
	return filepath.Join(home, ".config", "agents-manager")
}

func fakeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	}
	live := liveDir(home)
	if err := os.MkdirAll(live, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "config.toml"), []byte(seedText), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestShadowPathsThatReachTheLiveFileAreRefused(t *testing.T) {
	home := fakeHome(t)
	live := liveDir(home)
	cases := map[string]string{
		"exact":            filepath.Join(live, "config.toml"),
		"case-variant":     filepath.Join(live, "Config.toml"),
		"via-dir-symlink":  filepath.Join(home, "linkdir", "config.toml"),
		"via-file-symlink": filepath.Join(home, "shadow.toml"),
	}
	if err := os.Symlink(live, filepath.Join(home, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(live, "config.toml"), filepath.Join(home, "shadow.toml")); err != nil {
		t.Fatal(err)
	}
	for name, p := range cases {
		_, err := config.OpenShadowStore(context.Background(), p, localfs.New())
		if err == nil {
			t.Errorf("%s: opened the live config", name)
		}
	}
}

func TestSymlinkedShadowFileWritesThroughTheLinkAndKeepsIt(t *testing.T) {
	home := fakeHome(t)
	other := filepath.Join(t.TempDir(), "other.toml")
	if err := os.WriteFile(other, []byte(seedText), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "shadow.toml")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	s, err := config.OpenShadowStore(context.Background(), link, localfs.New())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Update(context.Background(), setHerdr("via-link")); err != nil {
		t.Fatalf("update: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was replaced by a regular file: %v", err)
	}
	raw, _ := os.ReadFile(other)
	if !strings.Contains(string(raw), `herdr_session = "via-link"`) {
		t.Fatalf("write did not reach the link target:\n%s", raw)
	}
}

func TestSymlinkToTheLiveFileIsRefused(t *testing.T) {
	home := fakeHome(t)
	live := liveDir(home)
	link := filepath.Join(home, "shadow.toml")
	if err := os.Symlink(filepath.Join(live, "config.toml"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := config.OpenShadowStore(context.Background(), link, localfs.New()); !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath, got %v", err)
	}
}

func TestInlineServerTableBecomesATableLikeRust(t *testing.T) {
	path := scratch(t, "server = { listen = '127.0.0.1:9' }\n")
	if err := openStore(t, path).Update(context.Background(), setHerdr("x")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "projects = []\n\n[server]\nlisten = \"127.0.0.1:9\"\nherdr_session = \"x\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
		t.Fatalf("got %q", raw)
	}
}

func TestMissingOwnedDefaultIsWrittenLikeRust(t *testing.T) {
	path := scratch(t, "[server]\nlisten = 'a'\n")
	if err := openStore(t, path).Update(context.Background(), func(c *config.Config) error {
		c.Server.Listen = "b"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "projects = []\n[server]\nlisten = \"b\"\nherdr_session = \"agents-manager\"\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n" {
		t.Fatalf("got %q", raw)
	}
}

func TestShadowStoreOutsideLiveDirOpens(t *testing.T) {
	fakeHome(t)
	path := scratch(t, seedText)
	if _, err := config.OpenShadowStore(context.Background(), path, localfs.New()); err != nil {
		t.Fatalf("open shadow: %v", err)
	}
}

func TestShadowStoreRefusesHardLinkedSettingsInACustomDataDir(t *testing.T) {
	fakeHome(t)
	live := t.TempDir()
	t.Setenv("AM_DATA_DIR", live)
	original := filepath.Join(live, "config.toml")
	if err := os.WriteFile(original, []byte("# fake settings\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "config.toml")
	if err := os.Link(original, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := config.OpenShadowStore(t.Context(), alias, localfs.New()); !errors.Is(err, config.ErrLivePath) {
		t.Fatalf("want ErrLivePath, got %v", err)
	}
}

func TestWaitingForAnotherWriteEndsAtTheCallersDeadline(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	entered, release := make(chan struct{}), make(chan struct{})
	s.SetBeforeCommitForTest(func() {
		close(entered)
		<-release
	})
	first := make(chan error, 1)
	go func() {
		first <- s.Update(context.Background(), func(c *config.Config) error {
			c.Server.Listen = "127.0.0.1:1"
			return nil
		})
	}()
	<-entered
	for _, call := range []struct {
		name string
		run  func(ctx context.Context) error
	}{
		{"update", func(ctx context.Context) error {
			return s.Update(ctx, func(c *config.Config) error {
				c.Server.Listen = "127.0.0.1:2"
				return nil
			})
		}},
		{"undo", func(ctx context.Context) error {
			return s.Undo(ctx, config.Change{Written: []byte("x")})
		}},
		{"fresh", func(ctx context.Context) error {
			_, err := s.Fresh(ctx)
			return err
		}},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		start := time.Now()
		err := call.run(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
			t.Fatalf("%s: error %v after %v", call.name, err, time.Since(start))
		}
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Get()
	if err != nil || cfg.Server.Listen != "127.0.0.1:1" {
		t.Fatalf("listen %q, error %v", cfg.Server.Listen, err)
	}
}
