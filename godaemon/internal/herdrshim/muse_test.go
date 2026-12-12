package herdrshim

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type museFixture struct {
	dir, shim, realBin, log string
}

func newMuseFixture(t *testing.T) museFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("muse shim uses POSIX shell")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "bots", "fixture")
	bin := filepath.Join(dir, "bin")
	realBin := filepath.Join(root, "fake")
	for _, path := range []string{bin, realBin} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f := museFixture{dir: dir, shim: filepath.Join(bin, "muse"), realBin: realBin, log: filepath.Join(root, "invoked")}
	for path, data := range map[string]string{
		f.shim:                         MuseShim(),
		filepath.Join(realBin, "muse"): "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$MUSE_TEST_LOG\"\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f museFixture) config(t *testing.T, run string) string {
	t.Helper()
	p := filepath.Join(f.dir, run+"-muse-hooks.json")
	if err := os.WriteFile(p, []byte(`{"fixture":"`+run+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f museFixture) run(t *testing.T, run, file, token string) error {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), f.shim, "-c", "hooks=@"+file)
	cmd.Env = []string{"PATH=" + filepath.Dir(f.shim) + ":" + f.realBin + ":/usr/bin:/bin", "AM_RUN_ID=" + run,
		"AM_BOT_ID=fixture", "AM_HOOK_TOKEN=" + token, "MUSE_TEST_LOG=" + f.log}
	return cmd.Run()
}

func TestMuseShimRefusesForeignHookPathBeforeExec(t *testing.T) {
	f := newMuseFixture(t)
	project := t.TempDir()
	config := filepath.Join(project, "hooks.json")
	if err := os.WriteFile(config, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t, "run-1", config, "fake-token"); err == nil {
		t.Fatal("foreign hooks accepted")
	}
	if entries, err := os.ReadDir(project); err != nil || len(entries) != 1 {
		t.Fatalf("project directory changed: %v, %v", entries, err)
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatalf("the real executable ran: %v", err)
	}
}

func TestMuseShimStopsIfTheRunSettingsCannotBeRead(t *testing.T) {
	f := newMuseFixture(t)
	config := filepath.Join(f.dir, "run-1-muse-hooks.json")
	if err := f.run(t, "run-1", config, "fake-token"); err == nil {
		t.Fatal("missing run settings were accepted")
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatalf("the real executable ran: %v", err)
	}
}

func TestMuseShimKeepsInterleavedRunCredentials(t *testing.T) {
	f := newMuseFixture(t)
	old, next := f.config(t, "run-old"), f.config(t, "run-next")
	if err := f.run(t, "run-next", next, "fake-next"); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t, "run-old", old, "fake-old"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.dir, "muse-hook-env")
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("credential directory is not private: %v", err)
	}
	kept := []string{"left-alone", ".muse-env.pending"}
	for _, name := range kept {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runs := map[string]string{"run-old": "fake-old", "run-next": "fake-next"}
	for _, run := range []string{"run-third", "run-fourth"} {
		token := "fake-" + run
		if err := f.run(t, run, f.config(t, run), token); err != nil {
			t.Fatal(err)
		}
		runs[run] = token
	}
	for _, name := range kept {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(raw) != "fixture" {
			t.Fatalf("other file changed: %s: %v", name, err)
		}
	}
	if err := f.run(t, "run-old", old, "fake-replacement"); err == nil {
		t.Fatal("the old run was allowed to overwrite its credentials")
	}
	for run, token := range runs {
		p := filepath.Join(f.dir, "muse-hook-env", run)
		got, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(got), "AM_HOOK_TOKEN="+token+"\n") {
			t.Fatalf("run %s lost its credentials: %v", run, err)
		}
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("run %s credentials are not private: %v", run, err)
		}
	}
	log, err := os.ReadFile(f.log)
	if err != nil || strings.Count(string(log), "\n") != len(runs) {
		t.Fatalf("unexpected real executable invocations: %q, %v", log, err)
	}
}

func TestMuseShimRefusesAnEnvDirectorySymlink(t *testing.T) {
	f := newMuseFixture(t)
	config := f.config(t, "run-1")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(f.dir, "muse-hook-env")); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t, "run-1", config, "fake-token"); err == nil {
		t.Fatal("symlinked environment directory accepted")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("foreign directory changed: %v, %v", entries, err)
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatalf("the real executable ran: %v", err)
	}
}

func TestMuseShimCleansItsTempAndDoesNotExecAfterPublishFails(t *testing.T) {
	f := newMuseFixture(t)
	config := f.config(t, "run-1")
	if err := os.WriteFile(filepath.Join(f.realBin, "ln"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t, "run-1", config, "fake-token"); err == nil {
		t.Fatal("failed publication was accepted")
	}
	if entries, err := os.ReadDir(filepath.Join(f.dir, "muse-hook-env")); err != nil || len(entries) != 0 {
		t.Fatalf("failed publication left a file: %v, %v", entries, err)
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatalf("the real executable ran: %v", err)
	}
}

func TestMuseShimAcceptsLinkedDataRoot(t *testing.T) {
	f := newMuseFixture(t)
	root := filepath.Dir(filepath.Dir(f.dir))
	alias := filepath.Join(t.TempDir(), "linked data")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	f.config(t, "run-1")
	config := filepath.Join(alias, "bots", "fixture", "run-1-muse-hooks.json")
	if err := f.run(t, "run-1", config, "fake-token"); err != nil {
		t.Fatalf("shim refused linked data root: %v", err)
	}
	if raw, err := os.ReadFile(f.log); err != nil || !strings.Contains(string(raw), `{"fixture":"run-1"}`) {
		t.Fatalf("fake muse did not receive run settings: %q, %v", raw, err)
	}
}

func TestMuseShimRejectsLinksBelowDataRoot(t *testing.T) {
	for _, layer := range []string{"bots", "bot", "bin"} {
		t.Run(layer, func(t *testing.T) {
			f := newMuseFixture(t)
			config := f.config(t, "run-1")
			reader := "#!/bin/sh\n: > \"$MUSE_TEST_LOG.read\"\nexec /bin/cat \"$@\"\n"
			if err := os.WriteFile(filepath.Join(f.realBin, "cat"), []byte(reader), 0o700); err != nil {
				t.Fatal(err)
			}
			link := map[string]string{"bots": filepath.Dir(f.dir), "bot": f.dir, "bin": filepath.Dir(f.shim)}[layer]
			moved := filepath.Join(t.TempDir(), layer)
			if err := os.Rename(link, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, link); err != nil {
				t.Fatal(err)
			}
			if err := f.run(t, "run-1", config, "fake-token"); err == nil {
				t.Fatal("shim accepted a link below the data root")
			}
			if _, err := os.Stat(f.log + ".read"); !os.IsNotExist(err) {
				t.Fatalf("shim read the linked settings: %v", err)
			}
			if _, err := os.Stat(f.log); !os.IsNotExist(err) {
				t.Fatalf("fake muse was invoked: %v", err)
			}
		})
	}
}

func TestMuseShimRejectsSameBotAndRunUnderAnotherRoot(t *testing.T) {
	f, other := newMuseFixture(t), newMuseFixture(t)
	f.config(t, "run-1")
	if err := f.run(t, "run-1", other.config(t, "run-1"), "fake-token"); err == nil {
		t.Fatal("shim accepted settings from another root")
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatalf("fake muse was invoked: %v", err)
	}
}
