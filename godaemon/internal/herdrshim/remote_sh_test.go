package herdrshim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type localSh struct{ path string }

func (localSh) PortMode() ports.Mode { return ports.ModeReplay }

func (localSh) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("not used by remote sync tests")
}

func (localSh) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used by remote sync tests")
}

func (l localSh) Exec(ctx context.Context, _ ports.HostFence, _ string, stdin []byte) (ports.ExecResult, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-s")
	cmd.Stdin = bytes.NewReader(stdin)
	if l.path != "" {
		cmd.Env = append(os.Environ(), "PATH="+l.path)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return ports.ExecResult{}, err
		}
		code = ee.ExitCode()
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errb.String(), ExitCode: code}, nil
}

func runScript(t *testing.T, script, path string) string {
	t.Helper()
	res, err := localSh{path: path}.Exec(context.Background(), ports.HostFence{HostID: "local"}, "", []byte(script))
	if err != nil {
		t.Fatal(err)
	}
	return res.Stdout
}

func runSync(t *testing.T, dirs, names []string, create bool) string {
	t.Helper()
	script, err := RemoteSyncScript(dirs, names, create)
	if err != nil {
		t.Fatal(err)
	}
	return runScript(t, script, "")
}

func writeShimFile(t *testing.T, path, body string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func backdate(t *testing.T, path string) {
	t.Helper()
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func mtimeOf(t *testing.T, path string) time.Time {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

func entriesOf(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func hiddenEntries(t *testing.T, dir string) []string {
	var out []string
	for _, n := range entriesOf(t, dir) {
		if strings.HasPrefix(n, ".") {
			out = append(out, n)
		}
	}
	return out
}

func parseOK(t *testing.T, out string) RemoteSync {
	t.Helper()
	r, err := ParseRemoteSync(out)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, out)
	}
	return r
}

func TestRemoteSyncReplacesOldShimsAtomicallyAndOnlyWhereTheyAlreadyExist(t *testing.T) {
	d := t.TempDir()
	b1, b2, b3, b4 := filepath.Join(d, "b1"), filepath.Join(d, "b2"), filepath.Join(d, "b3"), filepath.Join(d, "b4")
	writeShimFile(t, filepath.Join(b1, "bin", "herdr"), "#!/bin/sh\n# 舊版 herdr\n", 0o755)
	writeShimFile(t, filepath.Join(b1, "bin", "agm"), AgmShim(), 0o644)
	writeShimFile(t, filepath.Join(b2, "bin", "herdr"), HerdrShim(), 0o755)
	backdate(t, filepath.Join(b2, "bin", "herdr"))
	if err := os.MkdirAll(b3, 0o755); err != nil {
		t.Fatal(err)
	}
	writeShimFile(t, filepath.Join(b1, "bin", ".herdr.tmp-999"), "殘留的半截暫存檔", 0o644)
	backdate(t, filepath.Join(b1, "bin", ".herdr.tmp-999"))
	b2Mtime := mtimeOf(t, filepath.Join(b2, "bin", "herdr"))
	running, err := os.Open(filepath.Join(b1, "bin", "herdr"))
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()

	dirs := []string{b1, b2, b3, b4}
	names := []string{NameHerdr, NameAgm}
	out := runSync(t, dirs, names, false)
	r := parseOK(t, out)

	if len(r.Updated) != 2 || r.Updated[0] != b1+" herdr" || r.Updated[1] != b2+" agm" {
		t.Fatalf("updated = %+v, want b1 herdr (content differed) and b2 agm (herdr present, agm created)\n%s", r.Updated, out)
	}
	if len(r.Failed) != 0 {
		t.Fatalf("failed = %+v\n%s", r.Failed, out)
	}
	if got, _ := os.ReadFile(filepath.Join(b1, "bin", "herdr")); string(got) != HerdrShim() {
		t.Fatal("herdr shim content not replaced")
	}
	if modeOf(t, filepath.Join(b1, "bin", "herdr")) != 0o755 {
		t.Fatal("herdr shim must be 0755")
	}
	if modeOf(t, filepath.Join(b1, "bin", "agm")) != 0o755 {
		t.Fatal("agm with correct content but wrong mode must be chmodded")
	}
	if got, _ := os.ReadFile(filepath.Join(b1, "bin", "agm")); string(got) != AgmShim() {
		t.Fatal("agm content changed unexpectedly")
	}
	buf := make([]byte, 64)
	n, _ := running.Read(buf)
	if string(buf[:n]) != "#!/bin/sh\n# 舊版 herdr\n" {
		t.Fatalf("the running old shim must keep its inode and content, read %q", buf[:n])
	}
	if !mtimeOf(t, filepath.Join(b2, "bin", "herdr")).Equal(b2Mtime) {
		t.Fatal("identical content must not be rewritten (mtime changed)")
	}
	if got, _ := os.ReadFile(filepath.Join(b2, "bin", "agm")); string(got) != AgmShim() {
		t.Fatal("agm must be created for a bot whose herdr shim is present")
	}
	if modeOf(t, filepath.Join(b2, "bin", "agm")) != 0o755 {
		t.Fatal("created agm must be 0755")
	}
	if _, err := os.Stat(filepath.Join(b3, "bin")); !os.IsNotExist(err) {
		t.Fatal("a bot without bin must not get one")
	}
	if _, err := os.Stat(b4); !os.IsNotExist(err) {
		t.Fatal("a missing bot dir must not be created")
	}
	if left := hiddenEntries(t, filepath.Join(b1, "bin")); len(left) != 0 {
		t.Fatalf("stale temporaries must be cleaned: %v", left)
	}

	again := parseOK(t, runSync(t, dirs, names, false))
	if len(again.Updated) != 0 || len(again.Failed) != 0 {
		t.Fatalf("rerun must be a no-op: %+v", again)
	}
	if !mtimeOf(t, filepath.Join(b2, "bin", "herdr")).Equal(b2Mtime) {
		t.Fatal("rerun rewrote an identical shim")
	}
}

func TestRemoteSyncCleansStaleTempsWhenFindRejectsMaxdepth(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	bin := filepath.Join(bot, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(bin, ".herdr.tmp-stale")
	if err := os.WriteFile(stale, []byte("partial shim"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(d, "fakebin")
	writeShimFile(t, filepath.Join(fake, "find"), `#!/bin/sh
for arg do [ "$arg" != -maxdepth ] || exit 2; done
case " $* " in *" -mmin +10 "*) rm -f "$1";; esac
`, 0o755)

	script, err := RemoteSyncScript([]string{bot}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	out := runScript(t, script, fake+":/usr/bin:/bin")
	parseOK(t, out)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("BSD find must not leave an old temporary file behind")
	}
}

func TestRemoteSyncDoesNotFollowACollidingTemporarySymlink(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	bin := filepath.Join(bot, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(d, "precious-file")
	temporary := filepath.Join(bin, ".herdr.tmp-")
	if err := os.WriteFile(target, []byte("keep this content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeShimFile(t, filepath.Join(bin, "herdr"), "#!/bin/sh\n# old shim\n", 0o755)

	script, err := RemoteSyncScript([]string{bot}, []string{NameHerdr}, false)
	if err != nil {
		t.Fatal(err)
	}
	setup := fmt.Sprintf("tmp=%s$$\nln -s %s \"$tmp\" || exit 77\ntest -L \"$tmp\" || exit 77\n%s",
		hosts.SHQuote(temporary), hosts.SHQuote(target), script)
	out := runScript(t, setup, "")
	if got, _ := os.ReadFile(target); string(got) != "keep this content\n" {
		t.Fatalf("remote copy followed a temp symlink: %s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(bin, "herdr")); string(got) != HerdrShim() {
		t.Fatal("herdr shim not installed")
	}
	fi, err := os.Lstat(filepath.Join(bin, "herdr"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("herdr shim must not be a symlink")
	}
}

func TestRemoteCopyFailingMidwayLeavesOldShimAndNoPartialFile(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	writeShimFile(t, filepath.Join(bot, "bin", "herdr"), "#!/bin/sh\n# 舊版\n", 0o755)
	fake := filepath.Join(d, "fakebin")
	writeShimFile(t, filepath.Join(fake, "cp"), "#!/bin/sh\nhead -c 10 \"$1\" > \"$2\"\nexit 1\n", 0o755)

	script, err := RemoteSyncScript([]string{bot}, []string{NameHerdr}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := runScript(t, script, fake+":/usr/bin:/bin")
	r := parseOK(t, out)
	if len(r.Failed) != 1 || r.Failed[0] != bot+" herdr" || len(r.Updated) != 0 {
		t.Fatalf("parsed = %+v\n%s", r, out)
	}
	if got, _ := os.ReadFile(filepath.Join(bot, "bin", "herdr")); string(got) != "#!/bin/sh\n# 舊版\n" {
		t.Fatal("old shim must stay untouched")
	}
	if modeOf(t, filepath.Join(bot, "bin", "herdr")) != 0o755 {
		t.Fatal("old shim mode changed")
	}
	if names := entriesOf(t, filepath.Join(bot, "bin")); len(names) != 1 || names[0] != "herdr" {
		t.Fatalf("no partial temporary may remain: %v", names)
	}
}

func TestRemoteSyncScriptCutOffByDroppedConnectionChangesNothing(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	writeShimFile(t, filepath.Join(bot, "bin", "herdr"), "#!/bin/sh\n# 舊版\n", 0o755)
	script, err := RemoteSyncScript([]string{bot}, []string{NameHerdr, NameAgm}, false)
	if err != nil {
		t.Fatal(err)
	}
	loopAt := strings.Index(script, "for D in")
	loopEnd := loopAt + strings.Index(script[loopAt:], "\ndone\necho")
	cuts := []int{loopAt / 2, loopAt - 5, loopAt + 30, loopEnd - 3}
	for _, c := range cuts {
		for c > 0 && c < len(script) && script[c]&0xC0 == 0x80 {
			c--
		}
		out := runScript(t, script[:c], "")
		if _, err := ParseRemoteSync(out); err == nil {
			t.Fatalf("cut=%d: a cut-off script must not parse as success:\n%s", c, out)
		}
		if got, _ := os.ReadFile(filepath.Join(bot, "bin", "herdr")); string(got) != "#!/bin/sh\n# 舊版\n" {
			t.Fatalf("cut=%d: old shim changed", c)
		}
		if names := entriesOf(t, filepath.Join(bot, "bin")); len(names) != 1 || names[0] != "herdr" {
			t.Fatalf("cut=%d: leftovers %v", c, names)
		}
	}
}

func TestRemoteSyncCreatesMissingShimOnlyWhenAskedAndOnlyNamedOnes(t *testing.T) {
	d := t.TempDir()
	bot := filepath.Join(d, "bot")
	if err := os.MkdirAll(bot, 0o755); err != nil {
		t.Fatal(err)
	}
	r := parseOK(t, runSync(t, []string{bot}, []string{NameHerdr, NameAgm}, false))
	if len(r.Updated) != 0 {
		t.Fatalf("a reconnect must not create files: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(bot, "bin")); !os.IsNotExist(err) {
		t.Fatal("a reconnect must not create bin")
	}

	r = parseOK(t, runSync(t, []string{bot}, []string{NameHerdr}, true))
	if len(r.Updated) != 1 || r.Updated[0] != bot+" herdr" {
		t.Fatalf("updated = %+v", r.Updated)
	}
	if got, _ := os.ReadFile(filepath.Join(bot, "bin", "herdr")); string(got) != HerdrShim() {
		t.Fatal("herdr shim not created")
	}
	if modeOf(t, filepath.Join(bot, "bin", "herdr")) != 0o755 {
		t.Fatal("created shim must be 0755")
	}
	if _, err := os.Stat(filepath.Join(bot, "bin", "agm")); !os.IsNotExist(err) {
		t.Fatal("only the named shim may be installed")
	}
}
