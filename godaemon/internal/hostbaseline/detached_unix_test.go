//go:build linux || darwin

package hostbaseline

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type watchedExec struct {
	ports.HostExecPort
	ctx chan context.Context
}

func (w *watchedExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	w.ctx <- ctx
	return w.HostExecPort.Exec(ctx, fence, cmd, stdin)
}

type liveHome struct {
	t        *testing.T
	home     string
	svc      *Service
	exec     *watchedExec
	spawned  atomic.Int32
	started  *bufio.Reader
	released *os.File
}

const gateSync = `#!/bin/sh
if [ -e "$HOME/gate" ]; then
  /bin/rm -f "$HOME/gate"
  echo started > "$HOME/started"
  read -r go < "$HOME/released"
fi
exit 0
`

func newLiveHome(t *testing.T, issues ...string) *liveHome {
	t.Helper()
	l := &liveHome{t: t, home: t.TempDir(), exec: &watchedExec{HostExecPort: hostexec.New(hostexec.Config{LocalGeneration: 7}), ctx: make(chan context.Context, 1)}}
	bin := filepath.Join(l.home, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "sync"), []byte(gateSync), 0o755); err != nil {
		t.Fatal(err)
	}
	pipe := func(name string) *os.File {
		p := filepath.Join(l.home, name)
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	l.started, l.released = bufio.NewReader(pipe("started")), pipe("released")
	t.Setenv("HOME", l.home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	cache := baseline.NewCache()
	report := baseline.Report{IssuesKnown: true, CheckedAt: "2026-01-01T00:00:00Z"}
	for _, id := range issues {
		report.Issues = append(report.Issues, baseline.Issue{ID: id, Severity: baseline.Critical})
	}
	cache.Put("local", report)
	auth := &fakeAuthority{fence: ports.HostFence{HostID: "local", Generation: 7}}
	l.svc = newTestService(t, auth, l.exec, &fakeTasks{}, config.HostBaselineAsk, cache, NewAuto(), &l.spawned)
	return l
}

func (l *liveHome) put(rel, body string) {
	l.t.Helper()
	p := filepath.Join(l.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *liveHome) get(rel string) string {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.home, rel))
	if err != nil {
		l.t.Fatal(err)
	}
	return string(b)
}

func (l *liveHome) rev() string {
	l.t.Helper()
	plan, err := l.svc.Plan(context.Background(), "local")
	if err != nil {
		l.t.Fatal(err)
	}
	return plan["plan_rev"].(string)
}

func (l *liveHome) cancelMidway(call func(context.Context) (map[string]any, error)) map[string]any {
	l.t.Helper()
	l.put("gate", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type answer struct {
		body map[string]any
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		body, err := call(ctx)
		done <- answer{body, err}
	}()
	if _, err := l.started.ReadString('\n'); err != nil {
		l.t.Fatal(err)
	}
	running := <-l.exec.ctx
	cancel()
	if err := running.Err(); err != nil {
		l.t.Errorf("請求取消傳到了跑到一半的腳本：%v", err)
	}
	if budget, ok := ports.ExecBudget(running); !ok || budget != time.Minute {
		l.t.Errorf("腳本的時間上限 = %v %v", budget, ok)
	}
	if _, err := l.released.WriteString("go\n"); err != nil {
		l.t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		l.t.Fatalf("請求取消後沒有把腳本的結果解析完：%v", got.err)
	}
	return got.body
}

func (l *liveHome) noTemp() {
	l.t.Helper()
	err := filepath.WalkDir(l.home, func(p string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(filepath.Base(p), ".am-baseline.") {
			l.t.Errorf("留下暫存檔 %s", p)
		}
		return err
	})
	if err != nil {
		l.t.Fatal(err)
	}
}

func TestACancelledRequestLetsTheStartedApplyAndRestoreFinish(t *testing.T) {
	l := newLiveHome(t, "codex.config.toml:features.hooks", "claude.default.RTK.md")
	const original = "approval_policy = \"never\"\n[features]\nx = 1\n"
	l.put(".codex/config.toml", original)
	l.put(".claude/keep", "")
	rev := l.rev()
	body := l.cancelMidway(func(ctx context.Context) (map[string]any, error) { return l.svc.Apply(ctx, "local", rev, nil) })
	for _, o := range body["results"].([]Outcome) {
		if o.Result != baseline.Applied {
			t.Errorf("%+v", o)
		}
	}
	if got := l.get(".codex/config.toml"); !strings.Contains(got, "[features]\nhooks = true\n") {
		t.Errorf("config.toml = %q", got)
	}
	if l.get(".claude/RTK.md") == "" {
		t.Error("取消之後的那一項沒有補")
	}
	if n := l.spawned.Load(); n != 1 {
		t.Errorf("補齊後重新偵測 %d 次", n)
	}
	l.noTemp()

	id, _ := body["backup_id"].(*string)
	if id == nil {
		t.Fatalf("body = %v", body)
	}
	body = l.cancelMidway(func(ctx context.Context) (map[string]any, error) { return l.svc.Restore(ctx, "local", *id) })
	if files := body["files"].([]baseline.RestoredFile); len(files) != 2 || files[0].Result != "restored" || files[1].Result != "deleted" {
		t.Errorf("files = %v", files)
	}
	if got := l.get(".codex/config.toml"); got != original {
		t.Errorf("還原後 config.toml = %q", got)
	}
	if _, err := os.Stat(filepath.Join(l.home, ".claude/RTK.md")); !os.IsNotExist(err) {
		t.Errorf("取消之後的那一項沒有還原：%v", err)
	}
	if n := l.spawned.Load(); n != 2 {
		t.Errorf("還原後重新偵測累計 %d 次", n)
	}
	l.noTemp()
}
