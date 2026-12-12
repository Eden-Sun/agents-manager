package remotecargo

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func envHas(c command, kv string) bool {
	return slices.Contains(c.Env, kv)
}

func TestPasswordSSHKeepsSecretInEnvironmentNotArgv(t *testing.T) {
	t.Parallel()
	r := defaultRemote()
	r.Host, r.User = "h", "u"
	c := sshCommand(r, sshAuth{Mode: passwordAskpass, Password: "hunter2", AskpassHelper: "/d/remote-cargo-askpass.sh"})
	if c.Name != "ssh" || !envHas(c, "SSH_ASKPASS=/d/remote-cargo-askpass.sh") || !envHas(c, "SSH_ASKPASS_REQUIRE=force") || !envHas(c, "AM_SSH_PASSWORD=hunter2") {
		t.Fatalf("askpass env = %v", c.Name)
	}
	if !slices.Contains(c.Args, "NumberOfPasswordPrompts=1") || slices.ContainsFunc(c.Args, func(a string) bool { return strings.Contains(a, "hunter2") }) {
		t.Fatalf("askpass args = %v", c.Args)
	}
	c = sshCommand(r, sshAuth{Mode: passwordSshpass, Password: "hunter2"})
	if c.Name != "sshpass" || !envHas(c, "SSHPASS=hunter2") {
		t.Fatalf("sshpass = %s %v", c.Name, c.Args)
	}
	c = sshCommand(r, sshAuth{})
	if c.Name != "ssh" || c.Env != nil {
		t.Fatalf("key auth must not add secrets: name=%s env=%d", c.Name, len(c.Env))
	}
}

func TestBlankPasswordUsesKeyAuthAndIdentityFileReachesSSHAndRsync(t *testing.T) {
	t.Parallel()
	r := defaultRemote()
	r.Host, r.User, r.IdentityFile = "h", "u", "/keys/my key"
	c := sshCommand(r, sshAuth{})
	if c.Name != "ssh" || c.Env != nil || !slices.Contains(c.Args, "BatchMode=yes") {
		t.Fatalf("blank password: %+v", c)
	}
	i := slices.Index(c.Args, "-i")
	if i < 0 || c.Args[i+1] != "/keys/my key" || !slices.Contains(c.Args, "IdentitiesOnly=yes") {
		t.Fatalf("identity args = %v", c.Args)
	}
	rsh := rsyncRsh(r, false, false)
	if !strings.Contains(rsh, "BatchMode=yes") || !strings.Contains(rsh, "-i '/keys/my key' -o IdentitiesOnly=yes") {
		t.Fatalf("rsync rsh = %s", rsh)
	}
	if strings.Contains(rsyncRsh(defaultRemote(), false, false), "-i ") {
		t.Fatal("no identity_file must not add -i")
	}
	if err := checkIdentity(r); err == nil || !strings.Contains(err.Error(), "/keys/my key") {
		t.Fatalf("missing identity error = %v", err)
	}
	if err := checkIdentity(defaultRemote()); err != nil {
		t.Fatal(err)
	}
}

func TestEverySSHOfTheOffloadGivesUpOnASilentPeer(t *testing.T) {
	t.Parallel()
	r := defaultRemote()
	r.Host, r.User, r.SSHPort = "h", "u", 2222
	has := func(args []string, opt string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-o" && strings.HasPrefix(args[i+1], opt) {
				return true
			}
		}
		return false
	}
	variants := []command{
		sshCommand(r, sshAuth{}),
		sshCommand(r, sshAuth{Mode: passwordSshpass, Password: "pw"}),
		sshCommand(r, sshAuth{Mode: passwordAskpass, Password: "pw", AskpassHelper: "/d/askpass.sh"}),
	}
	for _, c := range variants {
		for _, opt := range []string{"ConnectTimeout=", "ServerAliveInterval=", "ServerAliveCountMax="} {
			if !has(c.Args, opt) {
				t.Fatalf("ssh missing %s: %v", opt, c.Args)
			}
		}
	}
	for _, v := range [][2]bool{{false, false}, {true, false}, {true, true}} {
		rsh := rsyncRsh(r, v[0], v[1])
		for _, opt := range []string{"ConnectTimeout=", "ServerAliveInterval=", "ServerAliveCountMax="} {
			if !strings.Contains(rsh, "-o "+opt) {
				t.Fatalf("rsync -e missing %s: %s", opt, rsh)
			}
		}
		if !strings.HasPrefix(rsh, "ssh -p 2222 ") {
			t.Fatalf("rsync -e = %s", rsh)
		}
	}
}

func TestOpenSSHVersionGateComparesNumbers(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"10.3p1, LibreSSL 3.3.6", "9.0p1", "8.4p1"} {
		if !openSSHAtLeast84(v) {
			t.Fatalf("%q must pass the gate", v)
		}
	}
	for _, v := range []string{"8.3p1", "7.9p1", "not a version"} {
		if openSSHAtLeast84(v) {
			t.Fatalf("%q must fail the gate", v)
		}
	}
}

func TestAskpassHelperIsWrittenOnceAndNotWorldReadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, err := askpassHelper(dir)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(body), "#!/bin/sh") || !strings.Contains(string(body), "$AM_SSH_PASSWORD") {
		t.Fatalf("helper body = %q", body)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %o", st.Mode().Perm())
	}
	before, _ := os.Stat(path)
	if again, err := askpassHelper(dir); err != nil || again != path {
		t.Fatalf("second call = %q, %v", again, err)
	}
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("unchanged helper must not be rewritten")
	}
}

func TestNoteNamesTheHostAndWhichCredentialsWereUsed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := defaultRemote()
	r.Host, r.User = "build.example", "bot"
	if got := describeAuth(r, dir); !strings.Contains(got, "ssh 預設的金鑰") {
		t.Fatalf("no password, no identity: %q", got)
	}
	r.IdentityFile = "/keys/k"
	if got := describeAuth(r, dir); !strings.Contains(got, "/keys/k") {
		t.Fatalf("identity: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, passwordFileName), []byte(BuildTarget{r: r}.PasswordRecord("pw\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := describeAuth(r, dir); !strings.Contains(got, dir) || !strings.Contains(got, "/keys/k") {
		t.Fatalf("password file plus identity: %q", got)
	}
}

func TestGrandchildHoldingStderrDoesNotStallAFinishedChild(t *testing.T) {
	t.Parallel()
	type result struct {
		code int
		err  error
	}
	errb := &lockedBuf{}
	ch := make(chan result, 1)
	go func() {
		code, err := runProc(osStarter{}, command{Name: "/bin/sh", Args: []string{"-c", "echo oops >&2; sleep 12 & exit 0"}}, runSpec{stderr: errb})
		ch <- result{code, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || r.code != 0 {
			t.Fatalf("code=%d err=%v", r.code, r.err)
		}
		if !strings.Contains(errb.String(), "oops") {
			t.Fatalf("stderr already read must be kept: %q", errb.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatal("a grandchild holding the pipe must not stall a finished child")
	}
}

func TestOverallLimitDefaultsTo12MinutesAndIsConfigurable(t *testing.T) {
	t.Parallel()
	if defaultRemote().TimeoutSecs != 720 {
		t.Fatalf("default = %d", defaultRemote().TimeoutSecs)
	}
	old, err := parseRemote([]byte("[build.remote]\nenabled = true\nhost = \"h\"\nuser = \"u\"\n"))
	if err != nil || old.TimeoutSecs != 720 {
		t.Fatalf("old config = %d, %v", old.TimeoutSecs, err)
	}
	set, err := parseRemote([]byte("[build.remote]\ntimeout_secs = 90\n"))
	if err != nil || set.TimeoutSecs != 90 {
		t.Fatalf("set = %d, %v", set.TimeoutSecs, err)
	}
	if limitText(720) != "12 分鐘" || limitText(90) != "90 秒" {
		t.Fatalf("limit text = %q / %q", limitText(720), limitText(90))
	}
	unlimited := newDeadline(0)
	unlimited.arm()
	if unlimited.stop() != nil {
		t.Fatal("0 means no limit")
	}
	d := newDeadline(1)
	if d.stop() != nil {
		t.Fatal("not armed: no clock")
	}
	d.arm()
	if d.at.IsZero() {
		t.Fatal("arm must set the clock")
	}
}

func TestHugeTimeoutDoesNotPanicAndHungSSHIsBounded(t *testing.T) {
	t.Parallel()
	d := newDeadline(^uint64(0))
	d.arm()
	if d.stop() != nil {
		t.Fatal("a huge limit must not expire at once")
	}
	started := time.Now()
	_, err := runProc(osStarter{}, command{Name: "sleep", Args: []string{"30"}}, runSpec{stop: timeoutStop(300 * time.Millisecond)})
	if err == nil || time.Since(started) > 25*time.Second {
		t.Fatalf("hung child must be bounded: err=%v elapsed=%v", err, time.Since(started))
	}
}

func TestEmptyArgumentSurvivesQuoting(t *testing.T) {
	t.Parallel()
	if shQuote("") != "''" {
		t.Fatalf("shQuote empty = %q", shQuote(""))
	}
	s := cargoRunScript("/r/0123456789abcdef/shared", "", "0123456789abcdef0123456789abcdef", 1, 0, []string{"test", "--", "", "a b"})
	if !strings.HasSuffix(s, " test -- '' 'a b'") {
		t.Fatalf("script = %s", s)
	}
}

func TestShellQuotingDoesNotAllowArgumentInjection(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"abc/def":           "abc/def",
		"x; touch /tmp/pwn": "'x; touch /tmp/pwn'",
		"a'b":               `'a'\''b'`,
	}
	for in, want := range cases {
		if got := shQuote(in); got != want {
			t.Fatalf("shQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHandEditedConfigWithMetacharactersNeverReachesSSH(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	args := []string{"test"}
	write := func(host, user, root string, port int) string {
		p := filepath.Join(dir, "c.toml")
		body := "[build.remote]\nenabled = true\nhost = \"" + host + "\"\nuser = \"" + user + "\"\nremote_root = \"" + root + "\"\nssh_port = " + strconv.Itoa(port) + "\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := decide(write("h.example", "u", ".cache/a/b", 2222), args, nil, EngineCargo, &strings.Builder{})
	if ok.Local {
		t.Fatalf("normal config must offload: %+v", ok)
	}
	bad := [][3]string{
		{"-oProxyCommand=touch /tmp/pwn", "u", "/r"},
		{"h;id", "u", "/r"},
		{"h h", "u", "/r"},
		{"h", "-oProxyCommand=touch /tmp/pwn", "/r"},
		{"h", "u;id", "/r"},
		{"h", "u", "/a/../b"},
		{"h", "u", "/a b"},
		{"h", "u", "$(touch /tmp/pwn)"},
		{"h", "u", "/a'b"},
		{"h", "u", "/a`id`"},
		{"h", "u", "-rf"},
	}
	for _, b := range bad {
		d := decide(write(b[0], b[1], b[2], 22), args, nil, EngineCargo, &strings.Builder{})
		if !d.Local || d.Reason == "" {
			t.Fatalf("%q %q %q must stay local with a reason: %+v", b[0], b[1], b[2], d)
		}
	}
}
