package joiner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func handles(dir string) []string {
	var out []string
	files, _ := filepath.Glob(dir + "/fd/*")
	for _, f := range files {
		if to, err := os.Readlink(f); err == nil {
			out = append(out, to)
		}
	}
	return out
}

func listening(t *testing.T, dir string) []string {
	t.Helper()
	open := map[string]string{}
	for _, table := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(dir + "/net/" + table)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if f := strings.Fields(line); len(f) > 9 && f[3] == "0A" {
				open["socket:["+f[9]+"]"] = f[1]
			}
		}
	}
	var out []string
	for _, h := range handles(dir) {
		if at, ok := open[h]; ok {
			out = append(out, at)
		}
	}
	return out
}

func pipesOf(t *testing.T, c *cdp) []string {
	t.Helper()
	var out []string
	for _, f := range []*os.File{c.in, c.out} {
		if err := control(f, func(fd uintptr) error {
			to, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(fd)))
			out = append(out, to)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestTheBrowserListensOnNoPortAndThePipeStaysPrivate(t *testing.T) {
	r := newRoom(t)
	if len(listening(t, "/proc/self")) == 0 {
		t.Fatal("the test server's own port was not seen, so the check proves nothing")
	}
	r.join2(t)
	j := newJoiner(t)

	children := make(chan []*exec.Cmd)
	joining := make(chan struct{})
	go func() {
		var all []*exec.Cmd
		defer func() { children <- all }()
		for {
			select {
			case <-joining:
				return
			case <-time.After(5 * time.Millisecond):
			}
			c := exec.Command("sleep", "60")
			if c.Start() == nil {
				all = append(all, c)
			}
		}
	}()
	s, err := j.open(context.Background(), r.link(""), testPassword)
	late := exec.Command("sleep", "60")
	lateErr := late.Start()
	close(joining)
	others := append(<-children, late)
	defer func() {
		for _, c := range others {
			if c.Process != nil {
				_ = c.Process.Kill()
				_ = c.Wait()
			}
		}
	}()
	if err != nil || lateErr != nil {
		t.Fatal(err, lateErr)
	}
	t.Cleanup(s.Leave)
	if err := s.SetGates(context.Background(), true, true, s.State().Closings); err != nil {
		t.Fatal(err)
	}
	talk(t, s).freq.Store(660)
	waitFor(t, 5*time.Second, "speech at the participant", func() bool { return r.heardByOther(660, 300) > 0.2 })

	profile, pid := record(t, j.cfg.Dir)
	pipes := pipesOf(t, s.page)
	holds := func(dir string) bool {
		return slices.ContainsFunc(handles(dir), func(h string) bool { return slices.Contains(pipes, h) })
	}
	main := "/proc/" + strconv.Itoa(pid)
	if !holds(main) || !holds("/proc/self") {
		t.Fatal("the pipe was not found where it must be, so the check proves nothing")
	}
	all := processesWith(profile)
	if len(all) < 5 {
		t.Fatalf("only %d browser processes", len(all))
	}
	for _, f := range all {
		dir := filepath.Dir(f)
		if ports := listening(t, dir); len(ports) != 0 {
			t.Errorf("%s listens on %v", dir, ports)
		}
		if dir != main && holds(dir) {
			t.Errorf("browser child %s holds the pipe", dir)
		}
		if len(handles(dir)) == 0 {
			t.Logf("%s shows no handles", dir)
		}
	}
	if len(others) < 20 {
		t.Fatalf("only %d other children were started", len(others))
	}
	for _, c := range others {
		if holds("/proc/" + strconv.Itoa(c.Process.Pid)) {
			t.Errorf("another child of the daemon holds the pipe")
		}
	}
	if _, err := os.Stat(filepath.Join(profile, "DevToolsActivePort")); err == nil {
		t.Error("the browser announced a debugging port")
	}
	t.Logf("%d browser processes, %d other children", len(all), len(others))
}

func TestAFrozenDaemonMutesAndLeavesToo(t *testing.T) {
	daemonGone(t, func(p *os.Process) error { return p.Signal(syscall.SIGSTOP) })
}

func TestAFrozenDaemonDoesNotDelayTheDeadline(t *testing.T) {
	r := newRoom(t)
	j := newJoiner(t)
	r.join2(t)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "JOINER_HELPER_LINK="+r.link(""), "JOINER_HELPER_DIR="+j.cfg.Dir, "JOINER_HELPER_CHROME="+j.cfg.Chrome, "JOINER_HELPER_ALONE=1500ms")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line := make([]byte, 200)
	n, _ := out.Read(line)
	if got := strings.TrimSpace(string(line[:n])); got != "open" {
		t.Fatalf("helper: %q", got)
	}
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	people(r, 1)
	waitFor(t, 8*time.Second, "the page leaving by itself", func() bool { return !r.leftAt().IsZero() })
	if d := r.leftAt().Sub(at); d < 1400*time.Millisecond || d > 3*time.Second {
		t.Errorf("left after %v", d)
	}
	_ = cmd.Process.Kill()
	if err := j.cleanup(); err != nil {
		t.Fatal(err)
	}
}
