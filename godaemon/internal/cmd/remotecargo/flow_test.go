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
	var notes []string
	e := flowEnvFor(ssh, &out, &errw)
	e.host.health = func(_ remoteCfg, reachable bool, reason string) {
		notes = append(notes, reason)
		if reachable {
			t.Fatalf("unreachable host must be recorded as unreachable")
		}
	}
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"check"}, newDeadline(0), "call-2", EngineCargo)
	if code != exitRunLocally {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", code, exitRunLocally, errw.String())
	}
	if !strings.Contains(errw.String(), "連不上外部編譯主機 bot@builder.invalid:22") {
		t.Fatalf("stderr must name the host:\n%s", errw.String())
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "Connection refused") {
		t.Fatalf("health notes = %q", notes)
	}
}

func TestOffloadQueueFullRecordsLocalFallbackAndRunsLocally(t *testing.T) {
	r, cwd, _ := localGuardHost(t)
	r.Host, r.User = "builder.invalid", "bot"
	ssh := &sshRouter{ssh: fakeStarter{code: exitQueueFull}, others: osStarter{}}
	var out, errw bytes.Buffer
	var events []offloadEvent
	e := flowEnvFor(ssh, &out, &errw)
	e.event = func(ev offloadEvent) { events = append(events, ev) }
	code := runOffload(e, []remoteCfg{r}, cwd, []string{"check"}, newDeadline(0), "call-3", EngineCargo)
	if code != exitRunLocally {
		t.Fatalf("exit = %d", code)
	}
	if len(events) != 1 || events[0].outcome != "local_fallback" || events[0].host != "builder.invalid" {
		t.Fatalf("events = %+v", events)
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
