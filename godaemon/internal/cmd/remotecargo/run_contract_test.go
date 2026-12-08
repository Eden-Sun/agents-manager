//go:build unix

package remotecargo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheRemoteRunRecordsItsGroupBeforeCheckingTheLease(t *testing.T) {
	t.Parallel()
	tok := "0123456789abcdef0123456789abcdef"
	s := cargoRunScript("/r/0123456789abcdef/shared", "", tok, 4, 8, []string{"test", "-p", "x; rm -rf ~"})
	pgid := strings.Index(s, `> "$d.pgid-`+tok+`"`)
	owner := strings.Index(s, `"$d.owner"`)
	cargo := strings.Index(s, "cargo --config")
	if pgid < 0 || owner < 0 || cargo < 0 || !(pgid < owner && owner < cargo) {
		t.Fatalf("order must be pgid < owner check < cargo: %s", s)
	}
	for _, want := range []string{
		"exit 126",
		"'x; rm -rf ~'",
		`PATH="$HOME/.cargo/bin:$PATH" CARGO_BUILD_JOBS=4 RUST_TEST_THREADS=8 env -u CARGO_TARGET_DIR -u CARGO_BUILD_TARGET_DIR -u CARGO_BUILD_BUILD_DIR cargo --config`,
		`build.target-dir="/r/0123456789abcdef/shared/target"`,
		`build.build-dir="/r/0123456789abcdef/shared/target"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in %s", want, s)
		}
	}
	if strings.Contains(s, "CARGO_TARGET_DIR=") {
		t.Fatalf("nested Cargo calls must not inherit this cache: %s", s)
	}
	if s := cargoRunScript("/r/0123456789abcdef/shared", "", tok, 4, 0, []string{"test"}); strings.Contains(s, "RUST_TEST_THREADS") {
		t.Fatalf("threads 0 must not set RUST_TEST_THREADS: %s", s)
	}
}

func TestTheRemoteTestThreadCapDefaultsToEightAndYieldsToTheCaller(t *testing.T) {
	t.Parallel()
	if got := defaultRemote().TestThreads; got != 8 {
		t.Fatalf("default test threads = %d", got)
	}
	cfg := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(cfg, []byte("[build.remote]\nenabled = true\nhost = \"h\"\nuser = \"u\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	off := decide(cfg, []string{"test"}, nil, EngineCargo, io.Discard)
	if len(off.Hosts) != 1 || off.Hosts[0].TestThreads != 8 {
		t.Fatalf("an old config without the key uses the default: %+v", off)
	}
	for _, c := range []struct {
		caller string
		want   int
	}{{"", 8}, {"4", 4}, {" 16 ", 16}, {"0", 8}, {"many", 8}} {
		if got := pickTestThreads(c.caller, 8); got != c.want {
			t.Fatalf("pickTestThreads(%q, 8) = %d, want %d", c.caller, got, c.want)
		}
	}
	if got := pickTestThreads("", 0); got != 0 {
		t.Fatalf("configured 0 means unset: %d", got)
	}
}

func TestLeaseTokenIsFixedFormatRandomAndNeverRepeats(t *testing.T) {
	t.Parallel()
	a := newLeaseToken()
	if len(a) != 32 {
		t.Fatalf("token length = %d", len(a))
	}
	for _, c := range a {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			t.Fatalf("token %q is not lowercase hex", a)
		}
	}
	seen := make(map[string]bool, 2000)
	for range 2000 {
		seen[newLeaseToken()] = true
	}
	if len(seen) != 2000 {
		t.Fatalf("random tokens repeated: %d distinct", len(seen))
	}
	script := guardScript("/r", "0123456789abcdef", "job-1-1", a, defaultAdmission(defaultRemote()))
	if !strings.Contains(script, "token="+a) {
		t.Fatal("the token goes into the script as is, without quotes")
	}
	if strings.Contains(script, "@TOKEN@") {
		t.Fatal("placeholder not replaced")
	}
}

func TestTheProductionGuardScriptIsByteIdenticalToTheRecordedDigests(t *testing.T) {
	t.Parallel()
	tok := "0123456789abcdef0123456789abcdef"
	trial := admission{Max: 3, Jobs: 5, SharedWaitSecs: 900, QueueWaitSecs: 3, Pool: 0, Try: true, MaxLoad: 12.5}
	queued := admission{Max: 0, Jobs: 12, SharedWaitSecs: 900, QueueWaitSecs: 3, Pool: 0}
	for _, c := range []struct {
		name string
		adm  admission
		want string
	}{
		{"trial", trial, "f3b491ede58c38c5e3ea9d46bf4577f1cf0f72f4e4e2547b8e4d3734ab6e995d"},
		{"queued", queued, "273a08ab21dbcd5a1c95f599f49fe01cda6fe2b257b9d5a5614710cdf21dcbcf"},
	} {
		s := guardScript("/r", "0123456789abcdef", "job-1-1", tok, c.adm)
		sum := sha256.Sum256([]byte(s))
		if got := hex.EncodeToString(sum[:]); got != c.want {
			t.Fatalf("%s guard script changed: digest %s", c.name, got)
		}
		if !strings.Contains(s, `awk -v m="$maxload" '{ exit !($1 > m) }' /proc/loadavg 2>/dev/null`) {
			t.Fatalf("%s: the production path must read /proc/loadavg", c.name)
		}
		if strings.Contains(s, "@LOADAVG@") {
			t.Fatalf("%s: placeholder not replaced", c.name)
		}
	}
}

func TestTheRemoteCapDefaultsToWhatTheHostsCoresAndRamCanTake(t *testing.T) {
	t.Parallel()
	if got := defaultRemote().MaxConcurrent; got != 0 {
		t.Fatalf("default = %d, want auto (0)", got)
	}
	cases := []struct {
		ncpu, memKB uint64
		jobs        int
		want        int
	}{
		{16, 65_000_000, 12, 3},
		{16, 65_000_000, 24, 2},
		{8, 15 * 1024 * 1024, 8, 1},
		{2, 4 * 1024 * 1024, 8, 1},
		{64, 256 * 1024 * 1024, 4, 17},
	}
	for _, c := range cases {
		if got := autoMaxConcurrent(c.ncpu, c.memKB, c.jobs); got != c.want {
			t.Fatalf("auto(%d cpu, %d kB, %d jobs) = %d, want %d", c.ncpu, c.memKB, c.jobs, got, c.want)
		}
	}
	set := defaultAdmission(remoteCfg{MaxConcurrent: 3, CargoJobs: 5})
	if set.Max != 3 || set.Jobs != 5 || set.SharedWaitSecs != sharedWaitSecs || set.QueueWaitSecs != queueWaitSecs {
		t.Fatalf("admission from config = %+v", set)
	}
	script := guardScript("/r", "0123456789abcdef", "job-1-1", newLeaseToken(), set)
	for _, want := range []string{
		"max=3; jobs=5; swait=900; qwait=3",
		fmt.Sprintf("(mem - %d) / %d", autoReserveKB, autoPerJobKB),
		"等了 $hw 秒拿到共用遠端 target",
		"秒共用遠端 target 還沒空出來",
		"這次改用獨立目錄（冷編譯，結束就刪）",
		"這次改在本機排隊",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script misses %q", want)
		}
	}
	if strings.Contains(script, "拿到遠端名額") {
		t.Fatal("the shared-lock wording must not mix with the slot wording")
	}
}

func TestAnOrphanedHelperStopsWhenItsParentShimIsGone(t *testing.T) {
	t.Parallel()
	ctl := newDeadline(0)
	ctl.parentPID = 4242
	ctl.parentNow = func() int { return 1 }
	started := time.Now()
	_, err := startLease(osStarter{}, command{Name: "sh", Args: []string{"-c", "exec sleep 60"}}, newLeaseToken(), ctl.stop, io.Discard)
	if err == nil {
		t.Fatal("the parent is gone: the lease must end")
	}
	if _, ok := ctl.interrupted(); !ok {
		t.Fatalf("the stop must be reported as an interruption: %v", err)
	}
	if took := time.Since(started); took >= 50*time.Second {
		t.Fatalf("took %v", took)
	}
	same := newDeadline(0)
	same.parentPID = 7
	same.parentNow = func() int { return 7 }
	if err := same.stop(); err != nil {
		t.Fatal("an unchanged parent keeps running")
	}
}

func TestASubdirectoryCallSyncsTheWorkspaceRootAndRunsInTheSameSubdirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mk := func(rel, manifest string) string {
		d := filepath.Join(root, rel)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if manifest != "" {
			if err := os.WriteFile(filepath.Join(d, "Cargo.toml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	pkg := "[package]\nname = \"p\"\nversion = \"0.1.0\"\n"
	ws := mk("ws", "[workspace]\nmembers = [\"daemon\"]\n")
	daemon := mk("ws/daemon", pkg)
	src := mk("ws/daemon/src", "")
	solo := mk("solo", pkg)
	soloSrc := mk("solo/src", "")
	bare := mk("bare/x", "")
	inner := mk("ws/tools", "[workspace]\n")
	innerSrc := mk("ws/tools/src", "")
	broken := mk("broken", "[workspace\n")
	for _, c := range []struct {
		name, cwd, wantRoot, wantSub string
	}{
		{"at the root", ws, ws, ""},
		{"member directory", daemon, ws, "daemon"},
		{"deeper subdirectory", src, ws, "daemon/src"},
		{"single package", solo, solo, ""},
		{"package subdirectory", soloSrc, solo, "src"},
		{"not a cargo project", bare, bare, ""},
		{"own workspace", innerSrc, inner, "src"},
		{"broken manifest", broken, broken, ""},
	} {
		gotRoot, gotSub := sourceRoot(c.cwd)
		if gotRoot != c.wantRoot || gotSub != c.wantSub {
			t.Fatalf("%s: sourceRoot = (%q, %q), want (%q, %q)", c.name, gotRoot, gotSub, c.wantRoot, c.wantSub)
		}
	}
	link := filepath.Join(root, "member-link")
	if err := os.Symlink(daemon, link); err != nil {
		t.Fatal(err)
	}
	if gotRoot, gotSub := sourceRoot(link); gotRoot != ws || gotSub != "daemon" {
		t.Fatalf("a symlinked member must still sync the workspace root: (%q, %q)", gotRoot, gotSub)
	}
}
