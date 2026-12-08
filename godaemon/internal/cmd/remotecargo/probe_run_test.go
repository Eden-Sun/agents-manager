package remotecargo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type sshAsLocalShell struct {
	env []string
}

func (s sshAsLocalShell) Start(c command) (process, error) {
	if c.Name != "ssh" {
		return osStarter{}.Start(c)
	}
	return osStarter{}.Start(command{Name: "sh", Args: []string{"-c", c.Args[len(c.Args)-1]}, Env: s.env})
}

func fakeRemoteHome(t *testing.T, cargoScript string, pathDirs ...string) (sshAsLocalShell, string) {
	t.Helper()
	bin := t.TempDir()
	if cargoScript != "" {
		if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(cargoScript), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	path := strings.Join(append([]string{bin}, pathDirs...), ":")
	return sshAsLocalShell{env: []string{"HOME=" + home, "PATH=" + path}}, bin
}

func TestRunProbeAndInstallReachTheRemoteShellThroughSSH(t *testing.T) {
	t.Parallel()
	cargo := "#!/bin/sh\ncase \"$1\" in --version) echo 'cargo 1.90.0' ;; clippy) echo 'clippy 0.1.90' ;; esac\n"
	s, _ := fakeRemoteHome(t, cargo, "/usr/bin", "/bin")
	r := defaultRemote()
	r.Host, r.User = "build.example", "bot"
	e := execEnv{starter: s}
	p, _, err := runProbe(e, r)
	if err != nil {
		t.Fatal(err)
	}
	if p.CargoVersion != "cargo 1.90.0" || p.ClippyVersion != "clippy 0.1.90" || p.ClippyMissing() {
		t.Fatalf("probe = %+v", p)
	}
	in, err := runInstall(e, r)
	if err != nil {
		t.Fatal(err)
	}
	if !in.AlreadyInstalled || in.CargoVersion != "cargo 1.90.0" || in.ClippyMissing {
		t.Fatalf("install = %+v", in)
	}
}

func TestInstallWithoutCurlReportsTheMissingPrerequisite(t *testing.T) {
	t.Parallel()
	s, _ := fakeRemoteHome(t, "")
	s.env = append(s.env, "PATH="+t.TempDir())
	r := defaultRemote()
	r.Host, r.User = "build.example", "bot"
	_, err := runInstall(execEnv{starter: s}, r)
	if err == nil || !strings.Contains(err.Error(), "rustup install failed") {
		t.Fatalf("install error = %v", err)
	}
}

func TestParseInstallSeparatesAlreadyInstalledFromFreshInstall(t *testing.T) {
	t.Parallel()
	fresh := parseInstall("INSTALLED=cargo 1.91.0\nCLIPPY_MISSING=1\n")
	if fresh.AlreadyInstalled || fresh.CargoVersion != "cargo 1.91.0" || !fresh.ClippyMissing {
		t.Fatalf("fresh = %+v", fresh)
	}
	have := parseInstall("ALREADY=cargo 1.90.0\nCC_MISSING=1\n")
	if !have.AlreadyInstalled || have.CargoVersion != "cargo 1.90.0" || !have.CCMissing || have.ClippyMissing {
		t.Fatalf("have = %+v", have)
	}
}
