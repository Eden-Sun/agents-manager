package trust

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const rustTrust = "../../../crates/am-base/src/trust.rs"

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var doc map[string]any
	if _, err := toml.Decode(text, &doc); err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	f, _ := doc["folders"].(map[string]any)
	return f
}

func folder(t *testing.T, text, p string) map[string]any {
	t.Helper()
	f, _ := decode(t, text)[p].(map[string]any)
	return f
}

func TestGrokMergeWritesWhatGrokWritesAndLeavesATrustedFolderAlone(t *testing.T) {
	t.Parallel()
	existing := "[folders.\"/Users/me/project/agents-manager\"]\ntrusted = true\ndecided_at = 1789389148\n"
	out, changed, err := GrokMerge(existing, []string{"/tmp/rt"}, 42)
	if err != nil || !changed {
		t.Fatalf("new folder is written: %v", err)
	}
	if f := folder(t, out, "/tmp/rt"); f["trusted"] != true || f["decided_at"] != int64(42) {
		t.Fatalf("%v", f)
	}
	if f := folder(t, out, "/Users/me/project/agents-manager"); f["decided_at"] != int64(1789389148) {
		t.Fatalf("%v", f)
	}
	if strings.Contains(out, "[folders]\n") {
		t.Fatalf("no bare [folders] header: %s", out)
	}
	if !strings.HasPrefix(out, existing) {
		t.Fatalf("the rest of the file is kept byte for byte: %s", out)
	}
	if _, changed, err := GrokMerge(out, []string{"/tmp/rt"}, 99); err != nil || changed {
		t.Fatal("already trusted")
	}
	if _, _, err := GrokMerge("folders = 3", []string{"/tmp/rt"}, 1); err == nil {
		t.Fatal("a wrong-shaped file is an error")
	}
	if _, _, err := GrokMerge("{ nope", []string{"/tmp/rt"}, 1); err == nil {
		t.Fatal("an unparseable file is an error")
	}
	if _, _, err := GrokMerge("[folders]\n\"/tmp/rt\" = 3\n", []string{"/tmp/rt"}, 1); err == nil {
		t.Fatal("a non-table folder entry is an error")
	}
}

func TestGrokMergeFlipsADeclinedFolderInPlace(t *testing.T) {
	t.Parallel()
	existing := "# mine\n[folders.\"/tmp/rt\"]\ntrusted = false\ndecided_at = 7\nnote = \"x\"\n\n[folders.\"/other\"]\ntrusted = true\n"
	out, changed, err := GrokMerge(existing, []string{"/tmp/rt"}, 42)
	if err != nil || !changed {
		t.Fatal(err)
	}
	want := "# mine\n[folders.\"/tmp/rt\"]\ntrusted = true\ndecided_at = 42\nnote = \"x\"\n\n[folders.\"/other\"]\ntrusted = true\n"
	if out != want {
		t.Fatalf("%q", out)
	}
	only, _, err := GrokMerge("[folders.\"/tmp/rt\"]\nnote = 1\n", []string{"/tmp/rt"}, 5)
	if err != nil || only != "[folders.\"/tmp/rt\"]\nnote = 1\ntrusted = true\ndecided_at = 5\n" {
		t.Fatalf("%q %v", only, err)
	}
	if _, _, err := GrokMerge("folders.\"/tmp/rt\".trusted = false\n", []string{"/tmp/rt"}, 5); !errors.Is(err, ErrUnsupportedLayout) {
		t.Fatalf("a dotted-key layout is refused instead of guessed: %v", err)
	}
	empty, _, err := GrokMerge("", []string{"/tmp/rt", "plain"}, 3)
	if err != nil || empty != "[folders.\"/tmp/rt\"]\ntrusted = true\ndecided_at = 3\n[folders.plain]\ntrusted = true\ndecided_at = 3\n" {
		t.Fatalf("%q %v", empty, err)
	}
}

func TestGrokStoreFollowsGrokHome(t *testing.T) {
	t.Parallel()
	if got := GrokStorePath(map[string]string{}, "/h"); got != "/h/.grok/trusted_folders.toml" {
		t.Fatal(got)
	}
	if got := GrokStorePath(map[string]string{"GROK_HOME": "/x/g2"}, "/h"); got != "/x/g2/trusted_folders.toml" {
		t.Fatal(got)
	}
	if got := GrokStorePath(map[string]string{"GROK_HOME": "~/g3"}, "/h"); got != "/h/g3/trusted_folders.toml" {
		t.Fatal(got)
	}
}

func TestRemoteTrustWriteSetsPrivateUmaskBeforeCreatingDirectories(t *testing.T) {
	t.Parallel()
	script := RemoteWriteScript("'/home/bot/.codex/config.toml'", "'missing'", "body")
	umask, mkdir := strings.Index(script, "umask 077"), strings.Index(script, "mkdir -p")
	if umask < 0 || mkdir < 0 || umask > mkdir {
		t.Fatalf("remote mkdir runs before private umask:\n%s", script)
	}
	if !strings.Contains(RemoteWriteScript("'f'", "'s'", "AM_TRUST_EOF"), "<<'AM_TRUST_EOF_'") {
		t.Fatal("the heredoc delimiter must not occur in the body")
	}
}

func rustLiteral(t *testing.T, src, marker string) string {
	t.Helper()
	i := strings.Index(src, marker)
	if i < 0 {
		t.Fatalf("marker %q not in the Rust source", marker)
	}
	i += strings.Index(src[i:], "\"") + 1
	var b strings.Builder
	for i < len(src) {
		c := src[i]
		switch {
		case c == '"':
			return b.String()
		case c == '\\':
			i++
			switch src[i] {
			case 'n':
				b.WriteByte('\n')
			case '\n':
				for i+1 < len(src) && strings.IndexByte(" \t\n", src[i+1]) >= 0 {
					i++
				}
			default:
				b.WriteByte(src[i])
			}
		default:
			b.WriteByte(c)
		}
		i++
	}
	t.Fatalf("unterminated literal after %q", marker)
	return ""
}

func TestScriptsMatchTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(rustTrust)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if got := rustLiteral(t, src, "const REMOTE_RESOLVE_SYMLINK_SH: &str ="); got != ResolveSymlinkSH {
		t.Fatalf("symlink script differs:\n%q\n%q", got, ResolveSymlinkSH)
	}
	write := rustLiteral(t, src, `"set -e\numask 077`)
	write = strings.NewReplacer("{store_q}", "'/s'", "{REMOTE_RESOLVE_SYMLINK_SH}", ResolveSymlinkSH, "{sum_q}", "'1 2'", "{delim}", "AM_TRUST_EOF", "{body}", "B").Replace(write)
	if got := RemoteWriteScript("'/s'", "'1 2'", "B"); got != write {
		t.Fatalf("write script differs:\n%q\n%q", got, write)
	}
	perPath := rustLiteral(t, src, "s.push_str(&format!(\"P=")
	tail := rustLiteral(t, src, "s.push_str(&format!(\n        \"F=")
	read := strings.ReplaceAll(strings.ReplaceAll(perPath, "{q}", hosts.SHQuote("/w")), "%%", "%") +
		strings.NewReplacer("{store_q}", "'/s'", "{REMOTE_RESOLVE_SYMLINK_SH}", ResolveSymlinkSH).Replace(tail)
	if got := RemoteReadScript("'/s'", []string{"/w"}); got != read {
		t.Fatalf("read script differs:\n%q\n%q", got, read)
	}
}

func TestParseRemoteRead(t *testing.T) {
	t.Parallel()
	paths, sum, body, err := ParseRemoteRead("AM_P=/a\nAM_P=/b\nAM_SUM=missing\n", 2)
	if err != nil || len(paths) != 2 || paths[1] != "/b" || sum != "missing" || body != "" {
		t.Fatalf("%v %q %q %v", paths, sum, body, err)
	}
	if _, _, body, _ := ParseRemoteRead("AM_SUM=1 2\nx = 1\n", 0); body != "x = 1\n" {
		t.Fatal(body)
	}
	for _, bad := range []string{"", "garbage\n", "AM_P=/a\nAM_SUM=1\n"} {
		if _, _, _, err := ParseRemoteRead(bad, 0); err == nil {
			t.Fatalf("an incomplete read is an error, never an empty file: %q", bad)
		}
	}
}

func newService(t *testing.T, home string, d Deps) *Service {
	t.Helper()
	d.LocalFS = localfs.New()
	d.LocalHome = func() (string, error) { return home, nil }
	d.Clock = apibotcore.NewLiveClock()
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func grokBot(env string) db.Bot {
	return db.Bot{ID: "g", Kind: "grok", EnvJSON: env}
}

func TestLocalPretrustWritesOnceKeepsModeAndFollowsTheSymlink(t *testing.T) {
	t.Parallel()
	home, work := t.TempDir(), t.TempDir()
	s := newService(t, home, Deps{})
	if warns := s.PretrustGrok(context.Background(), grokBot("{}"), LocalHost, work); len(warns) != 0 {
		t.Fatal(warns)
	}
	store := filepath.Join(home, ".grok", "trusted_folders.toml")
	raw, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	if f := folder(t, string(raw), real); f["trusted"] != true {
		t.Fatalf("the physical path is trusted: %s", raw)
	}
	if st, _ := os.Stat(store); st.Mode().Perm() != 0o600 {
		t.Fatalf("a new store is private: %v", st.Mode())
	}
	if st, _ := os.Stat(filepath.Dir(store)); st.Mode().Perm() != 0o700 {
		t.Fatalf("a new directory is private: %v", st.Mode())
	}
	if changed, err := s.MarkTrustedLocal(context.Background(), store, []string{real}); err != nil || changed {
		t.Fatal("already trusted is a no-op")
	}
	if err := os.Chmod(store, 0o640); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.MarkTrustedLocal(context.Background(), store, []string{"/another"}); err != nil || !changed {
		t.Fatal(err)
	}
	if st, _ := os.Stat(store); st.Mode().Perm() != 0o640 {
		t.Fatalf("the original mode is kept: %v", st.Mode())
	}
	dots := t.TempDir()
	target := filepath.Join(dots, "trusted_folders.toml")
	if err := os.WriteFile(target, []byte("# dotfiles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "trusted_folders.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkTrustedLocal(context.Background(), link, []string{"/w"}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink is kept")
	}
	if raw, _ := os.ReadFile(target); !strings.HasPrefix(string(raw), "# dotfiles\n") || folder(t, string(raw), "/w")["trusted"] != true {
		t.Fatalf("the link target is updated: %s", raw)
	}
	if err := os.WriteFile(target, []byte("{ nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkTrustedLocal(context.Background(), target, []string{"/x"}); err == nil {
		t.Fatal("an unreadable store is reported")
	}
	if raw, _ := os.ReadFile(target); string(raw) != "{ nope" {
		t.Fatal("and never overwritten")
	}
}

func TestPretrustFollowsTheIdentityAndBotEnvAndSkipsOtherKinds(t *testing.T) {
	t.Parallel()
	home, work := t.TempDir(), t.TempDir()
	identity := "g2"
	s := newService(t, home, Deps{IdentityEnv: func(_ context.Context, host, name string) (map[string]string, bool) {
		return map[string]string{"GROK_HOME": "~/id-home"}, host == LocalHost && name == "g2"
	}})
	bot := grokBot("{}")
	bot.Identity = &identity
	if warns := s.PretrustGrok(context.Background(), bot, LocalHost, work); len(warns) != 0 {
		t.Fatal(warns)
	}
	if _, err := os.Stat(filepath.Join(home, "id-home", "trusted_folders.toml")); err != nil {
		t.Fatal("the identity's GROK_HOME is used")
	}
	if warns := s.PretrustGrok(context.Background(), grokBot(`{"GROK_HOME":"$HOME/bot-home"}`), LocalHost, work); len(warns) != 0 {
		t.Fatal(warns)
	}
	if _, err := os.Stat(filepath.Join(home, "bot-home", "trusted_folders.toml")); err != nil {
		t.Fatal("the bot env wins and is $HOME-expanded")
	}
	other := db.Bot{Kind: "claude", EnvJSON: "{}"}
	if warns := s.PretrustGrok(context.Background(), other, LocalHost, work); warns != nil {
		t.Fatal(warns)
	}
	if warns := s.PretrustGrok(context.Background(), grokBot("{}"), LocalHost, "  "); warns != nil {
		t.Fatal(warns)
	}
	broke, _ := New(Deps{LocalFS: localfs.New(), LocalHome: func() (string, error) { return "", errors.New("no") }, Clock: apibotcore.NewLiveClock()})
	if warns := broke.PretrustGrok(context.Background(), grokBot("{}"), LocalHost, work); len(warns) != 1 {
		t.Fatal(warns)
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}

type shExec struct {
	mu    sync.Mutex
	home  string
	calls int
	hang  bool
}

func (e *shExec) PortMode() ports.Mode { return ports.ModeLive }

func (e *shExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	if e.hang {
		<-ctx.Done()
		return ports.ExecResult{}, ctx.Err()
	}
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	c.Env = []string{"HOME=" + e.home, "PATH=/usr/bin:/bin"}
	var out, errOut strings.Builder
	c.Stdout, c.Stderr = &out, &errOut
	code := 0
	if err := c.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return ports.ExecResult{}, err
		}
		code = exit.ExitCode()
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errOut.String(), ExitCode: code}, nil
}

func (*shExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return errors.New("unused")
}

func (*shExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("unused")
}

type fakeHosts struct{ home string }

func (h fakeHosts) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	if host != "m4p" {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (h fakeHosts) Home(context.Context, ports.HostFence) (string, error) { return h.home, nil }

func TestARemoteRunTrustsThePhysicalPathOverTheShellOnce(t *testing.T) {
	t.Parallel()
	remoteHome, work := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "wt")
	if err := os.Symlink(work, link); err != nil {
		t.Fatal(err)
	}
	ex := &shExec{home: remoteHome}
	s := newService(t, t.TempDir(), Deps{HostExec: ex, Hosts: fakeHosts{home: remoteHome}})
	if warns := s.PretrustGrok(context.Background(), grokBot("{}"), "m4p", link); len(warns) != 0 {
		t.Fatal(warns)
	}
	store := filepath.Join(remoteHome, ".grok", "trusted_folders.toml")
	raw, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	if folder(t, string(raw), real)["trusted"] != true {
		t.Fatalf("the remote physical path (pwd -P) is the key: %s", raw)
	}
	if st, _ := os.Stat(store); st.Mode().Perm() != 0o600 {
		t.Fatalf("a new remote store is private: %v", st.Mode())
	}
	calls := ex.calls
	if warns := s.PretrustGrok(context.Background(), grokBot("{}"), "m4p", link); len(warns) != 0 || ex.calls != calls+1 {
		t.Fatalf("already trusted stops after the read: %d calls, %v", ex.calls-calls, warns)
	}
	if warns := s.PretrustGrok(context.Background(), grokBot("{}"), "nowhere", link); len(warns) != 1 || !strings.Contains(warns[0], "unknown host") {
		t.Fatal(warns)
	}
}

func TestARemoteHostThatHangsIsBoundedByTheBudget(t *testing.T) {
	t.Parallel()
	ex := &shExec{hang: true}
	s := newService(t, t.TempDir(), Deps{HostExec: ex, Hosts: fakeHosts{home: "/h"}, Budget: 50 * time.Millisecond})
	start := time.Now()
	warns := s.PretrustGrok(context.Background(), grokBot("{}"), "m4p", "/w")
	if len(warns) != 1 || !strings.Contains(warns[0], "left to the trust dialog") {
		t.Fatal(warns)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the caller must get the warning within the budget")
	}
	unwired := newService(t, t.TempDir(), Deps{})
	if warns := unwired.PretrustGrok(context.Background(), grokBot("{}"), "m4p", "/w"); len(warns) != 1 {
		t.Fatal(warns)
	}
}
