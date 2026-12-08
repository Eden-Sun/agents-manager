package remotecargo

import (
	"bufio"
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

const testToken = "0123456789abcdef0123456789abcdef"

func testRemote() remoteCfg {
	r := defaultRemote()
	r.Host = "builder.example"
	r.User = "ci"
	return r
}

func TestShQuote(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":             "''",
		"plain/path-1": "plain/path-1",
		"two words":    "'two words'",
		"it's":         `'it'\''s'`,
		"$HOME":        "'$HOME'",
	}
	for in, want := range cases {
		if got := shQuote(in); got != want {
			t.Errorf("shQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGuardScriptFillsEveryPlaceholder(t *testing.T) {
	t.Parallel()
	a := defaultAdmission(testRemote())
	a.Max = 3
	a.Pool = 3
	a.Try = true
	a.MaxLoad = 1.5
	out := guardScript("/root dir", "0123456789abcdef", "job-1-2", testToken, a)
	for _, leftover := range []string{"@ROOT@", "@TOKEN@", "@MAXLOAD@", "@HEX16@", "@LOADAVG@"} {
		if strings.Contains(out, leftover) {
			t.Errorf("placeholder %s left in the script", leftover)
		}
	}
	for _, want := range []string{"root='/root dir';", "token=" + testToken, "max=3;", "try=1;", "maxload=1.50\n", "/proc/loadavg"} {
		if !strings.Contains(out, want) {
			t.Errorf("script misses %q", want)
		}
	}
}

func TestReadHandshakeParsesDirsDiskAndSlot(t *testing.T) {
	t.Parallel()
	in := "Welcome to the login banner\n" +
		"ROOT\t/home/ci/.cache/rc\n" +
		"DIR\t/home/ci/.cache/rc/0123456789abcdef/shared\t" + testToken + "\n" +
		"SLOT\t2\t4\n" +
		"D\t/home/ci/.cache/rc/0123456789abcdef/job-1-2\t1\t0\t42\n" +
		"F\t100\t200\n" +
		"OUTCOME\tshared\t7\t3\n" +
		"END\n"
	hs, obs, err := readHandshake(bufio.NewReader(strings.NewReader(in)))
	if err != nil {
		t.Fatal(err)
	}
	if hs.Root != "/home/ci/.cache/rc" || hs.Token != testToken || !strings.HasSuffix(hs.Dir, "/shared") {
		t.Fatalf("handshake = %+v", hs)
	}
	if !hs.HasSlot || hs.Slot != 2 || hs.SlotMax != 4 {
		t.Fatalf("slot = %+v", hs)
	}
	if !hs.HasDisk || hs.DiskFree != 100 || hs.DiskTotal != 200 {
		t.Fatalf("disk = %+v", hs)
	}
	if len(hs.Dirs) != 1 || !hs.Dirs[0].Locked || hs.Dirs[0].Busy || hs.Dirs[0].IdleSecs != 42 {
		t.Fatalf("dirs = %+v", hs.Dirs)
	}
	if obs.Outcome != "shared" || obs.SharedWaitSec == nil || *obs.SharedWaitSec != 7 || obs.SlotWaitSec == nil || *obs.SlotWaitSec != 3 {
		t.Fatalf("obs = %+v", obs)
	}
}

func TestReadHandshakeBusyAndEOFAreErrors(t *testing.T) {
	t.Parallel()
	_, _, err := readHandshake(bufio.NewReader(strings.NewReader("BUSY\t3\n")))
	var busy busyError
	if !errors.As(err, &busy) || busy.Waiters != 3 {
		t.Fatalf("BUSY err = %v", err)
	}
	_, _, err = readHandshake(bufio.NewReader(strings.NewReader("ROOT\t/r\n")))
	if err == nil || !strings.Contains(err.Error(), "exited before handing out a directory") {
		t.Fatalf("EOF err = %v", err)
	}
}

func TestStartLeaseHandsOutDirAndFinishClosesStdin(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{
		stdout:  "ROOT\t/r\nDIR\t/r/h/job\t" + testToken + "\nEND\n",
		stdinOK: true,
	}
	var errOut bytes.Buffer
	l, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	l.collect([]string{"/r/h/old-1", "/r/h/old-2"})
	code, err := l.finish()
	if err != nil || code != 0 {
		t.Fatalf("finish = %d, %v", code, err)
	}
	if got := fs.proc.stdin.written(); got != "rm /r/h/old-1\nrm /r/h/old-2\n" {
		t.Fatalf("stdin = %q", got)
	}
	if l.hs.Dir != "/r/h/job" {
		t.Fatalf("dir = %q", l.hs.Dir)
	}
}

func TestStartLeaseQueueFullMapsExit75(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{stdout: "Q\nQ\n", code: exitQueueFull, stdinOK: true}
	var errOut bytes.Buffer
	_, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	var qf queueFullError
	if !errors.As(err, &qf) {
		t.Fatalf("err = %v, want queueFullError", err)
	}
}

func TestStartLeaseSSHFailureIsUnreachableWithWhatSSHSaid(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{stdout: "", stderr: "Permission denied (publickey).\n", code: sshFailed, stdinOK: true}
	var errOut bytes.Buffer
	_, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	var un unreachableError
	if !errors.As(err, &un) || !strings.Contains(un.Why, "Permission denied") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(errOut.String(), "Permission denied") {
		t.Fatalf("stderr not relayed: %q", errOut.String())
	}
}

func TestStartLeaseRejectsForeignTokenAndReleasesIt(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{stdout: "ROOT\t/r\nDIR\t/r/h/job\tdeadbeefdeadbeefdeadbeefdeadbeef\nEND\n", stdinOK: true}
	var errOut bytes.Buffer
	_, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	if err == nil || !strings.Contains(err.Error(), "lease token") {
		t.Fatalf("err = %v", err)
	}
	if fs.proc.stdin.written() != "" {
		t.Fatal("nothing should be written to a rejected guard")
	}
}

func TestStartLeaseBusyIsReturnedAsBusy(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{stdout: "BUSY\t2\n", stdinOK: true}
	var errOut bytes.Buffer
	_, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	var busy busyError
	if !errors.As(err, &busy) || busy.Waiters != 2 {
		t.Fatalf("err = %v", err)
	}
}

func TestStartLeaseStopWhileQueuedKillsTheProcess(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{hang: true, stdinOK: true}
	var errOut bytes.Buffer
	stop := timeoutStop(30 * time.Millisecond)
	_, err := startLease(fs, command{Name: "ssh"}, testToken, stop, &errOut)
	var st stoppedError
	if !errors.As(err, &st) {
		t.Fatalf("err = %v, want stoppedError", err)
	}
	if !fs.proc.wasKilled() {
		t.Fatal("the queued ssh was not killed")
	}
}

func TestStartLeaseCannotStartReportsUnreachable(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{fail: errors.New("no such file")}
	var errOut bytes.Buffer
	_, err := startLease(fs, command{Name: "ssh"}, testToken, nil, &errOut)
	var un unreachableError
	if !errors.As(err, &un) || !strings.Contains(un.Why, "no such file") {
		t.Fatalf("err = %v", err)
	}
}

func TestSSHCommandKeepsPasswordOutOfArgv(t *testing.T) {
	t.Parallel()
	r := testRemote()
	r.IdentityFile = "/keys/id"
	c := sshCommand(r, sshAuth{Mode: passwordAskpass, Password: "s3cret", AskpassHelper: "/d/askpass"})
	if c.Name != "ssh" {
		t.Fatalf("name = %s", c.Name)
	}
	if strings.Contains(strings.Join(c.Args, " "), "s3cret") {
		t.Fatalf("password leaked into argv: %v", c.Args)
	}
	env := strings.Join(c.Env, "\n")
	for _, want := range []string{"AM_SSH_PASSWORD=s3cret", "SSH_ASKPASS=/d/askpass", "SSH_ASKPASS_REQUIRE=force"} {
		if !strings.Contains(env, want) {
			t.Errorf("env misses %s", want)
		}
	}
	args := strings.Join(c.Args, " ")
	for _, want := range []string{"NumberOfPasswordPrompts=1", "ConnectTimeout=15", "ServerAliveCountMax=3", "BatchMode=no", "-i /keys/id", "ci@builder.example"} {
		if !strings.Contains(args, want) {
			t.Errorf("argv misses %q in %s", want, args)
		}
	}
}

func TestSSHCommandWithSshpassAndKeyAuth(t *testing.T) {
	t.Parallel()
	c := sshCommand(testRemote(), sshAuth{Mode: passwordSshpass, Password: "pw"})
	if c.Name != "sshpass" || c.Args[0] != "-e" || c.Args[1] != "ssh" {
		t.Fatalf("sshpass argv = %s %v", c.Name, c.Args)
	}
	if !strings.Contains(strings.Join(c.Env, "\n"), "SSHPASS=pw") {
		t.Fatal("SSHPASS missing")
	}
	key := sshCommand(testRemote(), sshAuth{})
	joined := strings.Join(key.Args, " ")
	if !strings.Contains(joined, "BatchMode=yes") || key.Env != nil {
		t.Fatalf("key auth = %v env=%v", key.Args, key.Env)
	}
}

func TestHostShellWrapsScriptAsOneArgument(t *testing.T) {
	t.Parallel()
	c, err := hostShellCommand(testRemote(), sshAuth{}, "echo 'hi there'")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Args[len(c.Args)-1]; got != "sh -c 'echo '\\''hi there'\\'''" {
		t.Fatalf("login arg = %q", got)
	}
	r := testRemote()
	r.IdentityFile = "/definitely/missing/key"
	if _, err := hostShellCommand(r, sshAuth{}, "true"); err == nil || !strings.Contains(err.Error(), "identity_file") {
		t.Fatalf("missing identity err = %v", err)
	}
}

func TestCargoRunScriptCarriesTokenDirAndArgs(t *testing.T) {
	t.Parallel()
	out := cargoRunScript("/r/h/job-1", "daemon", testToken, 4, 8, []string{"test", "-p", "x y"})
	for _, want := range []string{
		"d=/r/h/job-1;",
		`"$d.pgid-` + testToken + `"`,
		"= " + testToken + " ]",
		`cd "$d"/daemon`,
		"CARGO_BUILD_JOBS=4 RUST_TEST_THREADS=8 env",
		`--config 'build.target-dir="/r/h/job-1/target"'`,
		`test -p 'x y'`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("script misses %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "@") {
		t.Fatalf("placeholder left: %s", out)
	}
}

func TestRunStreamingReturnsExitCodeAndOutput(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{stdout: "ok line\n", stderr: "warn\n", code: 0}
	var out, errOut bytes.Buffer
	code, err := runStreaming(fs, command{Name: "ssh"}, &out, &errOut, nil)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if out.String() != "ok line\n" || errOut.String() != "warn\n" {
		t.Fatalf("out=%q err=%q", out.String(), errOut.String())
	}
}

func TestRunStreamingStopsAtTheTimeLimit(t *testing.T) {
	t.Parallel()
	fs := &fakeStarter{hang: true, stdinOK: true}
	var out, errOut bytes.Buffer
	_, err := runStreaming(fs, command{Name: "ssh"}, &out, &errOut, timeoutStop(30*time.Millisecond))
	var st stoppedError
	if !errors.As(err, &st) || !strings.Contains(st.Error(), "time limit") {
		t.Fatalf("err = %v", err)
	}
	if !fs.proc.wasKilled() {
		t.Fatal("process not killed at the limit")
	}
}
