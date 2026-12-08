package hosts

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runSh(t *testing.T, script string, home string, stdin string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestSHQuoteEscapesSingleQuotes(t *testing.T) {
	if got := SHQuote("a'b c"); got != `'a'\''b c'` {
		t.Fatal(got)
	}
}

func TestRemotePathIsOneQuotedEntryPerDir(t *testing.T) {
	if RemotePathPrefix("") != "" || RemotePathPrefix("  ") != "" {
		t.Fatal("blank remote_path must produce nothing")
	}
	if got := RemotePathPrefix("/opt/x/bin"); got != "export PATH='/opt/x/bin':\"$PATH\"\n" {
		t.Fatal(got)
	}
	if got := RemotePathPrefix("/Users/me/my tools/bin;$(touch /tmp/pwned)"); got != "export PATH='/Users/me/my tools/bin;$(touch /tmp/pwned)':\"$PATH\"\n" {
		t.Fatal(got)
	}
}

func TestRemotePathExpandsLeadingHomeAndSplitsOnColon(t *testing.T) {
	cases := map[string]string{
		"$HOME/.local/bin":                   "export PATH=\"$HOME\"'/.local/bin':\"$PATH\"\n",
		"${HOME}/bin":                        "export PATH=\"$HOME\"'/bin':\"$PATH\"\n",
		"~/bin":                              "export PATH=\"$HOME\"'/bin':\"$PATH\"\n",
		"/opt/homebrew/bin:$HOME/.local/bin": "export PATH='/opt/homebrew/bin':\"$HOME\"'/.local/bin':\"$PATH\"\n",
		"/x/$HOME/bin":                       "export PATH='/x/$HOME/bin':\"$PATH\"\n",
		"$HOMEX/bin":                         "export PATH='$HOMEX/bin':\"$PATH\"\n",
		"$HOME/a;$(touch /tmp/pwned)":        "export PATH=\"$HOME\"'/a;$(touch /tmp/pwned)':\"$PATH\"\n",
	}
	for in, want := range cases {
		if got := RemotePathPrefix(in); got != want {
			t.Fatalf("%s: got %q want %q", in, got, want)
		}
	}
}

func TestRemotePathDirsExpandOnlyLeadingHome(t *testing.T) {
	if len(RemotePathDirs("", "/home/u")) != 0 {
		t.Fatal("empty remote_path has no dirs")
	}
	got := RemotePathDirs("/opt/homebrew/bin:$HOME/.local/bin:${HOME}/b:~/c:~", "/home/u")
	want := []string{"/opt/homebrew/bin", "/home/u/.local/bin", "/home/u/b", "/home/u/c", "/home/u"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	got = RemotePathDirs("/x/$HOME/bin:$HOMEX/bin:~u/bin", "/home/u")
	want = []string{"/x/$HOME/bin", "$HOMEX/bin", "~u/bin"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
}

func TestSSHPutScriptWritesThroughTempAndRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "file.txt")
	if out, err := runSh(t, SSHPutScript(target), dir, "hello\n"); err != nil {
		t.Fatalf("put failed: %v %s", err, out)
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "hello\n" {
		t.Fatalf("content %q %v", b, err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(filepath.Join(dir, "victim.txt"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := runSh(t, SSHPutScript(link), dir, "x"); err == nil {
		t.Fatal("a symlink target must be refused")
	}
	if _, err := os.Stat(filepath.Join(dir, "victim.txt")); err == nil {
		t.Fatal("the symlink destination must not be written")
	}
	linkDir := filepath.Join(dir, "linkdir")
	if err := os.Symlink(filepath.Join(dir, "sub"), linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := runSh(t, SSHPutScript(filepath.Join(linkDir, "z.txt")), dir, "x"); err == nil {
		t.Fatal("a symlinked parent directory must be refused")
	}
}

func TestSSHPutScriptRelativePathUsesDot(t *testing.T) {
	if !strings.HasPrefix(SSHPutScript("file.txt"), "d='.'; p='file.txt'") {
		t.Fatal(SSHPutScript("file.txt"))
	}
}

func TestTargetEpochFollowsMachineNotSettings(t *testing.T) {
	base := HostCfg{Name: "mac_builder", SSH: "mac_builder@100.64.0.2", HerdrSession: "agents-manager"}
	e := TargetEpoch(base)
	if e < 0 {
		t.Fatalf("epoch must drop the sign bit: %d", e)
	}
	if TargetEpoch(base) != e {
		t.Fatal("epoch must be deterministic")
	}
	same := []HostCfg{
		{Name: "mac_builder", SSH: base.SSH, HerdrSession: base.HerdrSession, RemotePath: "/opt/bin"},
		{Name: "mac_builder", SSH: base.SSH, HerdrSession: base.HerdrSession, SSHOpts: []string{"-o", "ConnectTimeout=5"}},
		{Name: "mac_builder", SSH: base.SSH, HerdrSession: base.HerdrSession, SharedSession: true},
	}
	for _, c := range same {
		if TargetEpoch(c) != e {
			t.Fatalf("%+v must not change the machine epoch", c)
		}
	}
	changed := []HostCfg{
		{SSH: "mac_builder@10.0.0.9", HerdrSession: base.HerdrSession},
		{SSH: base.SSH, SSHPort: 2222, HerdrSession: base.HerdrSession},
		{SSH: base.SSH, HerdrSession: "other"},
	}
	for _, c := range changed {
		if TargetEpoch(c) == e {
			t.Fatalf("%+v must be another machine", c)
		}
	}
}

func TestCfgDiffersIgnoresNameAndSharedFlag(t *testing.T) {
	a := HostCfg{Name: "a", SSH: "x", SSHPort: 22}
	if CfgDiffers(a, HostCfg{Name: "b", SSH: "x", SSHPort: 22, SharedSession: true}) {
		t.Fatal("name and shared_session are not forward-shaping")
	}
	url := "http://h"
	if !CfgDiffers(a, HostCfg{Name: "a", SSH: "x", SSHPort: 22, DaemonURL: &url}) {
		t.Fatal("daemon_url change must reconnect")
	}
	if !CfgDiffers(a, HostCfg{Name: "a", SSH: "x", SSHPort: 22, SSHOpts: []string{"-v"}}) {
		t.Fatal("ssh_opts change must reconnect")
	}
}

func TestParseSSHConnection(t *testing.T) {
	ok, good := ParseSSHConnection("100.64.0.9 51234 100.64.0.2 22")
	if !good || ok != netip.MustParseAddr("100.64.0.9") {
		t.Fatalf("got %v %v", ok, good)
	}
	v6, good := ParseSSHConnection("2001:db8::1 54321 2001:db8::2 22")
	if !good || v6 != netip.MustParseAddr("2001:db8::1") {
		t.Fatalf("got %v %v", v6, good)
	}
	for _, bad := range []string{
		"",
		"100.64.0.9 51234 100.64.0.2",
		"100.64.0.9 0 100.64.0.2 22",
		"0.0.0.0 51234 100.64.0.2 22",
		"fe80::1%en0 51234 100.64.0.2 22",
		"fe80::1%eth0 51234 100.64.0.2 22",
		"100.64.0.9 51234 fe80::2%eth0 22",
		"100.64.0.9 51234 fe80::2%en0 22",
		"1.2.3.4%eth0 51234 100.64.0.2 22",
		"100.64.0.9 51234 100.64.0.2 22 extra",
		"not-ip 1 2.2.2.2 2",
	} {
		if _, ok := ParseSSHConnection(bad); ok {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

func TestRemoteRootFor(t *testing.T) {
	if RemoteRootFor("", false) != ".config/agents-manager" {
		t.Fatal("default root")
	}
	if RemoteRootFor("dev", true) != ".config/agents-manager/instances/dev" {
		t.Fatal("instance root")
	}
}

func TestOwnedCoversAgentsAndPanesByAnyId(t *testing.T) {
	o := NewOwned()
	o.Panes["p1"] = true
	o.Tabs["t2"] = true
	o.Workspaces["w3"] = true
	if !o.CoversAgent("x", "x", "p1") || !o.CoversAgent("x", "t2", "x") || !o.CoversAgent("w3", "x", "x") {
		t.Fatal("any owned id covers the agent")
	}
	if o.CoversAgent("w", "t", "p") {
		t.Fatal("foreign ids must not be covered")
	}
	if o.CoversPane("", "", "") {
		t.Fatal("empty ids must never match")
	}
}

func TestFlaggedInAndTaggedLabel(t *testing.T) {
	hs := []HostCfg{{Name: "mac", SharedSession: true}, {Name: "linux"}}
	if !FlaggedIn(hs, "mac") || FlaggedIn(hs, "linux") || FlaggedIn(hs, "local") || FlaggedIn(hs, "missing") {
		t.Fatal("only a named shared host is flagged")
	}
	if TaggedLabel("quota", "ab12") != "quota@ab12" {
		t.Fatal("label")
	}
}
