package remotecargo

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type sshRouter struct {
	ssh    fakeStarter
	rsync  routeStarter
	others osStarter
}

func (s *sshRouter) Start(c command) (process, error) {
	switch c.Name {
	case "ssh":
		f := s.ssh
		return f.Start(c)
	case "rsync", "sshpass":
		return s.rsync.Start(c)
	}
	return s.others.Start(c)
}

func fakeCargo(t *testing.T, home string, code int) string {
	t.Helper()
	dir := filepath.Join(home, ".cargo", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "cargo.log")
	body := "#!/bin/sh\necho \"$@\" >> " + log + "\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "cargo"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return log
}

func flowEnvFor(starter starter, out, errw *bytes.Buffer) offloadEnv {
	return offloadEnv{
		host:   hostEnv{starter: starter, stderr: errw},
		rsync:  "rsync",
		stdout: out,
		stderr: errw,
	}
}

func TestOffloadRunsCargoOnTheLocalExecutorAndReturnsItsExitCode(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	home := os.Getenv("HOME")
	log := fakeCargo(t, home, 3)
	if err := os.WriteFile(filepath.Join(cwd, "Cargo.toml"), []byte("[workspace]\nmembers = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rs := &routeStarter{rsync: []fakeStarter{rsyncOK()}}
	var out, errw bytes.Buffer
	e := flowEnvFor(rs, &out, &errw)
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"check", "--workspace"}, newDeadline(0), "call-1", EngineCargo)
	if code != 3 {
		t.Fatalf("exit = %d, stderr:\n%s", code, errw.String())
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("fake cargo was not run: %v", err)
	}
	if !strings.Contains(string(raw), "check --workspace") {
		t.Fatalf("cargo args = %q", raw)
	}
}

func TestOffloadWithUnreachableHostFallsBackToLocalAndNotesHealth(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	r.Host, r.User, r.SSHPort = "builder.invalid", "bot", 22
	ssh := &sshRouter{
		ssh:    fakeStarter{code: sshFailed, stderr: "ssh: Connection refused"},
		others: osStarter{},
	}
	var out, errw bytes.Buffer
	e := flowEnvFor(ssh, &out, &errw)
	e.host.dataDir = t.TempDir()
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"check"}, newDeadline(0), "call2", EngineCargo)
	if code != exitRunLocally {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", code, exitRunLocally, errw.String())
	}
	if !strings.Contains(errw.String(), "連不上外部編譯主機 bot@builder.invalid:22") {
		t.Fatalf("stderr must name the host:\n%s", errw.String())
	}
	h, ok := readHealth(e.host.dataDir, "bot@builder.invalid:22")
	if !ok || h.Reachable || h.Reason == nil || !strings.Contains(*h.Reason, "Connection refused") {
		t.Fatalf("health = %+v, ok=%v", h, ok)
	}
}

func TestOffloadQueueFullRecordsLocalFallbackAndRunsLocally(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	r.Host, r.User = "builder.invalid", "bot"
	ssh := &sshRouter{ssh: fakeStarter{code: exitQueueFull}, others: osStarter{}}
	var out, errw bytes.Buffer
	e := flowEnvFor(ssh, &out, &errw)
	e.host.dataDir = t.TempDir()
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"check"}, newDeadline(0), "call3", EngineCargo)
	if code != exitRunLocally {
		t.Fatalf("exit = %d", code)
	}
	raw, err := os.ReadFile(filepath.Join(e.host.dataDir, eventFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"outcome":"local_fallback"`) || !strings.Contains(string(raw), `"host":"builder.invalid"`) {
		t.Fatalf("events = %s", raw)
	}
	if _, err := os.Stat(filepath.Join(e.host.dataDir, runsDir)); err != nil {
		t.Fatalf("run registry dir missing: %v", err)
	}
	if left := listRuns(e.host.dataDir); len(left) != 0 {
		t.Fatalf("finished call must leave no run record: %+v", left)
	}
}

func TestOffloadEngineBlazeIsRefusedUntilPorted(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	var out, errw bytes.Buffer
	e := flowEnvFor(&routeStarter{}, &out, &errw)
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"clippy"}, newDeadline(0), "call-4", EngineBlaze)
	if code != exitEngineNotEnabled {
		t.Fatalf("exit = %d", code)
	}
}
