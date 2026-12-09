package hosts

import (
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const rustHostsSrc = "../../../crates/am-base/src/hosts.rs"

func rustRemoteSessionTemplate(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(rustHostsSrc)
	if err != nil {
		t.Fatalf("read rust source: %v", err)
	}
	fn := regexp.MustCompile(`(?s)pub fn remote_session_script\(.*?\n    \}\n`).FindString(string(raw))
	if fn == "" {
		t.Fatal("remote_session_script not found in hosts.rs")
	}
	m := regexp.MustCompile(`(?s)format!\(\s*r#"(.*?)"#`).FindStringSubmatch(fn)
	if m == nil {
		t.Fatal("raw format literal not found in remote_session_script")
	}
	return m[1]
}

func rustFormatted(t *testing.T, cfg HostCfg, shared bool) string {
	t.Helper()
	sharedFlag := "0"
	if shared {
		sharedFlag = "1"
	}
	s := rustRemoteSessionTemplate(t)
	s = strings.ReplaceAll(s, "{q}", SHQuote(cfg.HerdrSession))
	s = strings.ReplaceAll(s, "{shared}", sharedFlag)
	s = strings.ReplaceAll(s, "{rounds}", strconv.Itoa(RemoteSessionWaitRounds))
	s = strings.ReplaceAll(s, "{{", "{")
	return strings.ReplaceAll(s, "}}", "}")
}

func testCfg() HostCfg {
	return HostCfg{Name: "mac_builder", SSH: "mac_builder@100.64.0.2", HerdrSession: "agents-manager", SSHPort: SSHDefaultPort}
}

func TestRemoteSessionScriptIsByteIdenticalToRust(t *testing.T) {
	for _, shared := range []bool{false, true} {
		for _, sess := range []string{"agents-manager", "it's shared"} {
			cfg := testCfg()
			cfg.HerdrSession = sess
			want := rustFormatted(t, cfg, shared)
			if got := RemoteSessionScript(cfg, shared); got != want {
				t.Fatalf("shared=%v session=%q: script differs from hosts.rs remote_session_script", shared, sess)
			}
		}
	}
}

func TestRemoteSessionScriptHasNoPredictableTmpPathsAndParses(t *testing.T) {
	script := RemoteSessionScript(testCfg(), false)
	for _, old := range []string{"/tmp/am-systemctl.err", "/tmp/am-launchctl.err", "/tmp/herdr-"} {
		if strings.Contains(script, old) {
			t.Fatalf("script must not use %s", old)
		}
	}
	for _, need := range []string{"mktemp", ".config/agents-manager/herdr-", "umask 077"} {
		if !strings.Contains(script, need) {
			t.Fatalf("script must contain %q", need)
		}
	}
	if out, err := exec.Command("/bin/sh", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v: %s", err, out)
	}
}

func TestRemoteSessionProbeGetsMoreTimeThanItsOwnScriptWaits(t *testing.T) {
	if RemoteSessionTimeout.Seconds() < float64(2*(RemoteSessionWaitRounds+2)) {
		t.Fatal("ssh timeout must exceed twice the script's own wait")
	}
	if !strings.Contains(RemoteSessionScript(testCfg(), false), "while [ $i -lt "+strconv.Itoa(RemoteSessionWaitRounds)+" ]") {
		t.Fatal("script must use the same wait rounds constant")
	}
	if RemoteSessionTimeout != 60*time.Second {
		t.Fatalf("timeout = %v", RemoteSessionTimeout)
	}
}

func TestSSHArgsPutConnectTimeoutAfterUsersOptsSoTheyCanOverride(t *testing.T) {
	cfg := testCfg()
	cfg.SSHOpts = []string{"-o", "ConnectTimeout=60"}
	args := SSHArgs(cfg)
	at := func(needle string) int {
		for i, a := range args {
			if strings.HasPrefix(a, needle) {
				return i
			}
		}
		return -1
	}
	ours, theirs := at("ConnectTimeout=15"), at("ConnectTimeout=60")
	if ours < 0 || theirs < 0 || theirs > ours {
		t.Fatalf("args = %v", args)
	}
	if !contains(SSHArgs(testCfg()), "ConnectTimeout=15") {
		t.Fatal("default ConnectTimeout missing")
	}
}

func TestSSHArgsAddsPortOnlyWhenNotDefault(t *testing.T) {
	cfg := testCfg()
	cfg.SSHPort = 2222
	if a := SSHArgs(cfg); !contains(a, "-p") || !contains(a, "2222") {
		t.Fatalf("args = %v", a)
	}
	cfg.SSHPort = SSHDefaultPort
	if contains(SSHArgs(cfg), "-p") {
		t.Fatal("port 22 must not add -p")
	}
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func TestParseRemoteSession(t *testing.T) {
	out := "AM_HOME=/home/u  \r\nAM_SSH_CONNECTION=100.64.0.9 50000 100.64.0.2 22\nAM_MODE=launchd\nAM_OK=1\nAM_SOCK=/home/u/.config/herdr/sessions/x/herdr.sock\nAM_LIST x\n"
	s := ParseRemoteSession(out)
	if s.Home != "/home/u" || s.Mode != "launchd" || !s.OK || s.Sock != "/home/u/.config/herdr/sessions/x/herdr.sock" {
		t.Fatalf("parsed = %+v", s)
	}
	if want := netip.MustParseAddr("100.64.0.9"); s.SSHSource != want {
		t.Fatalf("source = %v", s.SSHSource)
	}
	empty := ParseRemoteSession("nothing\n")
	if empty.Mode != "?" || empty.OK || empty.SSHSource.IsValid() {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestShortDirIsNamespacedByInstance(t *testing.T) {
	prod := ShortDir("", false)
	a := ShortDir("a1b2c3d4e5f6a7b8", true)
	b := ShortDir("00112233445566ff", true)
	if prod == a || a == b {
		t.Fatalf("prod=%s a=%s b=%s", prod, a, b)
	}
	if ShortDir("a1b2c3d4e5f6a7b8", true) != a {
		t.Fatal("same instance must map to the same directory")
	}
}

func TestForwardedSocketPathFitsAFUnixAtMaxNameLength(t *testing.T) {
	dir := ShortDir("0123456789abcdef", true)
	name := strings.Repeat("a", 32)
	for _, suffix := range []string{"ctl", "sock"} {
		if p := dir + "/" + name + "." + suffix; len(p) > 100 {
			t.Fatalf("%s is %d bytes", p, len(p))
		}
	}
}
