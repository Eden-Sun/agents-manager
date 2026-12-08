//go:build unix

package remotecargo

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type fakeRemote struct {
	base string
	home string
	cwd  string
	data string
	cfg  remoteCfg
}

func newFakeRemote(t *testing.T, timeoutSecs uint64, cargoBody string) fakeRemote {
	t.Helper()
	base := t.TempDir()
	bin := filepath.Join(base, "fakebin")
	home := filepath.Join(base, "home")
	for _, d := range []string{bin, filepath.Join(home, ".cargo", "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecFile(t, filepath.Join(home, ".cargo", "bin", "cargo"), cargoBody)
	writeExecFile(t, filepath.Join(bin, "ssh"), "for a; do last=$a; done\nHOME='"+home+"' exec setsid sh -c \"$last\"\n")
	writeExecFile(t, filepath.Join(bin, "rsync"), "for a; do src=$dest; dest=$a; done\nd=${dest#*:}\nmkdir -p \"$d\" && cp -a \"${src}.\" \"$d\"\n")
	cwd := filepath.Join(base, "work")
	if err := os.MkdirAll(filepath.Join(cwd, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "Cargo.toml"), []byte("[package]\nname = \"p\"\nversion = \"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(base, "data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := remoteCfg{
		Enabled:         true,
		Host:            "fake",
		User:            "me",
		SSHPort:         22,
		RemoteRoot:      filepath.Join(base, "rc"),
		CargoJobs:       1,
		TestThreads:     0,
		TimeoutSecs:     timeoutSecs,
		MaxSharedGB:     20,
		SharedIdleHours: 3,
		MaxSharedDirs:   12,
	}
	return fakeRemote{base: base, home: home, cwd: cwd, data: data, cfg: cfg}
}

func (f fakeRemote) offloadEnv(stdout, stderr io.Writer) offloadEnv {
	return offloadEnv{
		host: hostEnv{
			starter:  osStarter{},
			dataDir:  f.data,
			stderr:   stderr,
			auth:     func(remoteCfg) (sshAuth, error) { return sshAuth{}, nil },
			describe: func(remoteCfg) string { return "fake" },
		},
		rsync:  "rsync",
		stdout: stdout,
		stderr: stderr,
	}
}

func startedCargoPIDs(t *testing.T, base string) []int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(base, "rc", "*", "cargo-started-*"))
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, m := range matches {
		n, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(m), "cargo-started-"))
		if err == nil {
			pids = append(pids, n)
		}
	}
	return pids
}
