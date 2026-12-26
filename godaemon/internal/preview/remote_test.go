package preview

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

const remoteBase = "/Users/me/proj"

func split(parts ...string) string {
	return strings.Join(parts, "__AGM_PREVIEW_SPLIT__\n")
}

func macScan() string {
	return split(
		"  101 node /Users/me/proj/web/node_modules/.bin/vite --host 127.0.0.1\n  202 /usr/sbin/sshd -D\n  303 python3 -m http.server 9000\n",
		"p101\nn127.0.0.1:5173\np202\nn*:22\np303\nn*:9000\n",
		"p101\nfcwd\nn/Users/me/proj/web\np202\nfcwd\nn/\np303\nfcwd\nn/Users/me/other\n",
	)
}

func TestARemoteScanListsDevServersWithTheirRemoteCwd(t *testing.T) {
	roots := []string{remoteBase}
	got, ok := ParseScan(macScan(), roots)
	if !ok || !reflect.DeepEqual(got, []ViteProc{{101, 5173, "/Users/me/proj/web", "vite"}}) {
		t.Fatal(got)
	}
	if got, ok := ParseScan(split("", "", ""), roots); !ok || got == nil || len(got) != 0 {
		t.Fatal("沒有 listen＝沒有，不是問不到")
	}
	if _, ok := ParseScan("  101 node vite\n", roots); ok {
		t.Fatal("腳本沒跑完（少分隔線）＝問不到")
	}
	if !strings.Contains(ScanScript(), "-d cwd") || strings.Contains(ScanScript(), "/proc") {
		t.Fatal("macOS 沒有 /proc，cwd 走 lsof")
	}
}

func TestRemoteScanExcludesGoDaemonButKeepsNormalDevServers(t *testing.T) {
	roots := []string{remoteBase}
	out := split(
		"  101 node /Users/me/proj/web/node_modules/.bin/vite --host 127.0.0.1\n  104 node server.js\n  105 /Users/me/proj/target/release/agents-managerd-go serve\n",
		"p101\nn127.0.0.1:5173\np104\nn127.0.0.1:3000\np105\nn127.0.0.1:7788\n",
		"p101\nfcwd\nn/Users/me/proj/web\np104\nfcwd\nn/Users/me/proj/app\np105\nfcwd\nn/Users/me/proj\n",
	)
	got, ok := ParseScan(out, roots)
	want := []ViteProc{
		{PID: 104, Port: 3000, Cwd: "/Users/me/proj/app", Kind: "unknown"},
		{PID: 101, Port: 5173, Cwd: "/Users/me/proj/web", Kind: "vite"},
	}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestARemoteRepoKeyKeepsTheRemoteAbsolutePath(t *testing.T) {
	k, ok := ParseRepo(split("/Users/me/proj/.git\n", "git@github.com:me/proj.git\n"))
	if !ok || k != rk("/Users/me/proj/.git", "git@github.com:me/proj.git") {
		t.Fatal(k)
	}
	if _, ok := ParseRepo(split("", "")); ok {
		t.Fatal("不是 git repo")
	}
	if _, ok := ParseRepo(""); ok {
		t.Fatal()
	}
	if !strings.Contains(RepoScript("/Users/me/a b"), "'/Users/me/a b'") {
		t.Fatal("路徑要 quote")
	}
}

func TestSameDirOnARemoteHostIsAnythingUnderTheBotCwd(t *testing.T) {
	p := func(pid int32, cwd string) ViteProc { return ViteProc{pid, 5173, cwd, "vite"} }
	got := RemoteSameDirs(remoteBase, []ViteProc{p(1, "/Users/me/proj/web"), p(2, "/Users/me/projx"), p(3, "/Users/me/other")})
	if !reflect.DeepEqual(got, []string{remoteBase, "/Users/me/proj/web"}) {
		t.Fatal(got)
	}
}

type fakeShell map[string]*string

func (f fakeShell) Run(_ context.Context, script string) (string, bool) {
	v, ok := f[script]
	if !ok || v == nil {
		return "", false
	}
	return *v, true
}

func TestTheRemoteEnvAnswersThroughTheShellAndNeverSpawnsOrCloses(t *testing.T) {
	ctx := context.Background()
	m := fakeShell{ScanScript(): sp(macScan()), PortScript(5173): sp("101\n"), PortScript(5174): sp(""), RepoScript(remoteBase): sp(split("/Users/me/proj/.git", ""))}
	env := RemoteEnv{Shell: m}
	if got, _ := env.ScanServers(ctx, []string{remoteBase}); len(got) != 1 {
		t.Fatal(got)
	}
	if !env.PortListening(ctx, 5173) || env.PortListening(ctx, 5174) {
		t.Fatal()
	}
	if s := env.PortState(ctx, 5174); s == nil || *s {
		t.Fatal("SSH 問到了、沒人在聽")
	}
	if env.PortState(ctx, 5175) != nil {
		t.Fatal("SSH 問不到＝不知道，不是沒人在聽")
	}
	if k, _ := env.RepoKey(ctx, remoteBase); k.Common != "/Users/me/proj/.git" {
		t.Fatal(k)
	}
	if _, err := env.Spawn(ctx, "p", remoteBase, "bunx vite"); err == nil {
		t.Fatal()
	}
	if env.ClosePane(ctx, "p") {
		t.Fatal("遠端沒有我們的 pane，什麼都不關")
	}
}

func TestANilRemoteShellAnswersUnknown(t *testing.T) {
	ctx := context.Background()
	env := RemoteEnv{}
	if env.PortState(ctx, 1) != nil || env.PortReleased(ctx, 1) {
		t.Fatal()
	}
	if _, ok := env.ScanServers(ctx, nil); ok {
		t.Fatal()
	}
}
