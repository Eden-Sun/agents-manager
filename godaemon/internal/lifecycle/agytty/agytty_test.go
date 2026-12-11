package agytty

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func proc(argv []string, pid *int64) herdr.ProcessInfo {
	return herdr.ProcessInfo{Argv: argv, Pid: pid}
}

func pid(n int64) *int64 { return &n }

func TestTTYNamesAreAcceptedOnlyAsDeviceStyleNames(t *testing.T) {
	t.Parallel()
	for tty, want := range map[string]bool{"ttys002": true, "pts/12": true, "?": false, "??": false, "": false, "pts/1;rm": false, "pts/1 x": false, "$(id)": false,
		"ttyé1": false, "pts/１": false, "ｔｔｙ1": false, "tty٣": false, "ttyΩ": false, "a_b-c/9": true} {
		if ValidTTY(tty) != want {
			t.Fatalf("ValidTTY(%q) = %v", tty, !want)
		}
	}
}

func TestPSLineSplitsTTYFromArgs(t *testing.T) {
	t.Parallel()
	for line, want := range map[string][2]string{"ttys014  /Users/me/.local/bin/agy --x": {"ttys014", "/Users/me/.local/bin/agy --x"}, "pts/12 agy": {"pts/12", "agy"}} {
		tty, args, ok := ParsePSLine(line)
		if !ok || tty != want[0] || args != want[1] {
			t.Fatalf("%q -> %q %q %v", line, tty, args, ok)
		}
	}
	if _, _, ok := ParsePSLine("??"); ok {
		t.Fatal("?? has no args")
	}
}

func TestArgsMustStartWithAgyByBasename(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]bool{"agy": true, "/home/u/.local/bin/agy --resume x": true, "node /x/agy.js": false, "/bin/bash": false, "/Users/me/Application Support/agy": false,
		"notagy": false, "/opt/xagy --x": false, "/x/agy.js": false, "agy.js": false, "agyx": false, "": false, "  ": false} {
		if ArgsAreAgy(args) != want {
			t.Fatalf("ArgsAreAgy(%q) = %v", args, !want)
		}
	}
}

func TestOnlyASingleAgyForegroundProcessYieldsAPid(t *testing.T) {
	t.Parallel()
	check := func(procs []herdr.ProcessInfo, want int64, ok bool, why string) {
		t.Helper()
		got, gotOK := AgyPID(procs)
		if got != want || gotOK != ok {
			t.Fatalf("%s: got %d %v", why, got, gotOK)
		}
	}
	check([]herdr.ProcessInfo{proc([]string{"/usr/local/bin/agy"}, pid(4242))}, 4242, true, "one agy")
	check([]herdr.ProcessInfo{proc([]string{"bash"}, pid(1))}, 0, false, "bash")
	check([]herdr.ProcessInfo{proc([]string{"agy"}, pid(1)), proc([]string{"agy"}, pid(2))}, 0, false, "多顆 agy 不猜")
	check([]herdr.ProcessInfo{proc([]string{"agy"}, nil)}, 0, false, "沒有 pid 不做")
	check([]herdr.ProcessInfo{proc([]string{"agy"}, pid(0))}, 0, false, "pid 0")
	check(nil, 0, false, "empty")
	argv0 := "/opt/agy"
	check([]herdr.ProcessInfo{{Argv0: &argv0, Pid: pid(7)}}, 7, true, "argv0 when argv is empty")
	for _, name := range []string{"notagy", "/opt/xagy", "/x/agy.js", "agy.js", "agyx", "agy2", "/usr/bin/agy/", "agy --x", ""} {
		check([]herdr.ProcessInfo{proc([]string{name}, pid(4242))}, 0, false, "argv[0] "+name)
		other := name
		check([]herdr.ProcessInfo{{Argv0: &other, Pid: pid(4242)}}, 0, false, "argv0 "+name)
	}
	check([]herdr.ProcessInfo{proc([]string{"node", "/x/agy"}, pid(4242))}, 0, false, "只看第一個引數")
	check([]herdr.ProcessInfo{{Argv: []string{"bash"}, Argv0: &argv0, Pid: pid(4242)}}, 0, false, "argv 有值就不看 argv0")
	check([]herdr.ProcessInfo{proc([]string{"notagy"}, pid(1)), proc([]string{"/bin/agy"}, pid(2)), proc([]string{"/opt/xagy"}, pid(3))}, 2, true, "旁邊名字像 agy 的行程不算")
	check([]herdr.ProcessInfo{proc([]string{"agy"}, pid(-1))}, 0, false, "負的 pid")
}

func TestRestoreScriptOnlyTouchesTheOneTTYItWasGiven(t *testing.T) {
	t.Parallel()
	s := RestoreScript(4242, "pts/12")
	if !strings.Contains(s, "pid=4242\n") || !strings.Contains(s, "tty='pts/12'\n") || strings.Contains(s, "@PID@") || strings.Contains(s, "@TTY@") {
		t.Fatal(s)
	}
	if DiscoverScript(9) != "ps -o tty=,args= -p 9 2>/dev/null" {
		t.Fatal(DiscoverScript(9))
	}
}

func TestRestoreScriptTurnsEchoOffOnlyWhenItIsOn(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	dir := t.TempDir()
	log, on := filepath.Join(dir, "log"), filepath.Join(dir, "stty_on")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("ps", "#!/bin/sh\ncase \"$*\" in *tty=*) echo null ;; *args=*) echo agy ;; esac\n")
	stub("stty", "#!/bin/sh\necho \"$*\" >> "+log+"\ncase \"$*\" in *-a*) if [ -e "+on+" ]; then echo 'echo echoe echoctl'; else echo '-echo echoe echoctl'; fi ;; esac\n")
	run := func(script string) string {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
	p := int64(sleeper.Process.Pid)
	if got := run(RestoreScript(p, "null")); got != "ok" {
		t.Fatalf("echo 關著（-echo echoe echoctl）：不改，got %q", got)
	}
	if b, err := os.ReadFile(log); err == nil && strings.Contains(string(b), "-echo") {
		t.Fatalf("stty was told -echo: %s", b)
	}
	if err := os.WriteFile(on, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := run(RestoreScript(p, "null")); got != "restored" {
		t.Fatalf("echo 開著：關掉，got %q", got)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "-echo") {
		t.Fatalf("log %s", b)
	}
}

type fakeProcs struct {
	procs []herdr.ProcessInfo
	err   error
}

func (f fakeProcs) PaneProcessInfo(string) ([]herdr.ProcessInfo, error) { return f.procs, f.err }

type fakeShell struct {
	replies []ports.ExecResult
	errs    []error
	scripts []string
	hosts   []string
}

func (f *fakeShell) Sh(_ context.Context, host, script string, timeout time.Duration) (ports.ExecResult, error) {
	if timeout != ScriptTimeout {
		panic("timeout " + timeout.String())
	}
	i := len(f.scripts)
	f.scripts, f.hosts = append(f.scripts, script), append(f.hosts, host)
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	if i < len(f.replies) {
		return f.replies[i], err
	}
	return ports.ExecResult{}, err
}

func TestRestoreEchoWalksDiscoverThenRestoreOnTheBotsHost(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	agy := fakeProcs{procs: []herdr.ProcessInfo{proc([]string{"/bin/agy"}, pid(42))}}
	for _, c := range []struct {
		name    string
		procs   fakeProcs
		replies []ports.ExecResult
		errs    []error
		want    Outcome
		scripts int
	}{
		{"restored", agy, []ports.ExecResult{{Stdout: "pts/3 /bin/agy --x\n"}, {Stdout: "restored\n"}}, nil, Restored, 2},
		{"already off", agy, []ports.ExecResult{{Stdout: "pts/3 agy"}, {Stdout: "ok"}}, nil, OK, 2},
		{"restore says skip", agy, []ports.ExecResult{{Stdout: "pts/3 agy"}, {Stdout: "skip"}}, nil, Skip, 2},
		{"restore exits non-zero", agy, []ports.ExecResult{{Stdout: "pts/3 agy"}, {Stdout: "failed", ExitCode: 1}}, nil, Failed, 2},
		{"restore errors", agy, []ports.ExecResult{{Stdout: "pts/3 agy"}}, []error{nil, errors.New("ssh")}, Failed, 2},
		{"ps exits non-zero", agy, []ports.ExecResult{{Stdout: "pts/3 agy", ExitCode: 1}}, nil, Skip, 1},
		{"non-ascii tty", agy, []ports.ExecResult{{Stdout: "ttyé1 agy"}}, nil, Skip, 1},
		{"args only end in agy", agy, []ports.ExecResult{{Stdout: "pts/3 /opt/xagy"}}, nil, Skip, 1},
		{"ps errors", agy, nil, []error{errors.New("ssh")}, Failed, 1},
		{"no tty", agy, []ports.ExecResult{{Stdout: "?? agy"}}, nil, Skip, 1},
		{"not agy any more", agy, []ports.ExecResult{{Stdout: "pts/3 /bin/bash"}}, nil, Skip, 1},
		{"unsafe tty", agy, []ports.ExecResult{{Stdout: "pts/1;rm agy"}}, nil, Skip, 1},
		{"no agy process", fakeProcs{procs: []herdr.ProcessInfo{proc([]string{"bash"}, pid(1))}}, nil, nil, Skip, 0},
		{"process read fails", fakeProcs{err: errors.New("herdr")}, nil, nil, Failed, 0},
	} {
		sh := &fakeShell{replies: c.replies, errs: c.errs}
		if got := RestoreEcho(context.Background(), sh, "mac", c.procs, "p1"); got != c.want || len(sh.scripts) != c.scripts {
			t.Fatalf("%s: got %v after %d scripts %q", c.name, got, len(sh.scripts), sh.scripts)
		}
		for i, s := range sh.scripts {
			if sh.hosts[i] != "mac" {
				t.Fatalf("%s: host %q", c.name, sh.hosts[i])
			}
			if i == 0 && s != DiscoverScript(42) {
				t.Fatalf("%s: discover %q", c.name, s)
			}
			if i == 1 && s != RestoreScript(42, "pts/3") {
				t.Fatalf("%s: restore %q", c.name, s)
			}
		}
	}
}
