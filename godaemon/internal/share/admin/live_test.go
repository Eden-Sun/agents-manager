package admin

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recExec struct {
	res   ports.ExecResult
	err   error
	block bool
	calls []string
	stdin [][]byte
}

func (r *recExec) Exec(ctx context.Context, f ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	r.calls = append(r.calls, string(f.HostID)+"|"+cmd)
	r.stdin = append(r.stdin, stdin)
	if r.block {
		<-ctx.Done()
		return ports.ExecResult{}, ctx.Err()
	}
	return r.res, r.err
}

var remoteFence = ports.HostFence{HostID: "m4p", Generation: 3}

func TestHostTransportExecGoesThroughTheHostExecPort(t *testing.T) {
	r := &recExec{res: ports.ExecResult{Stdout: "AMRFS 1\n\x00\xffbin"}}
	tr := HostTransport{Port: r}
	out, err := tr.Exec(bg, remoteFence, "echo hi", nil, time.Second)
	if err != nil || string(out) != "AMRFS 1\n\x00\xffbin" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := tr.Exec(bg, remoteFence, "cat", []byte("payload"), time.Second); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || r.calls[0] != "m4p|echo hi" || r.stdin[0] != nil || string(r.stdin[1]) != "payload" {
		t.Fatalf("%v %q", r.calls, r.stdin)
	}
}

func TestHostTransportExecFailsClosed(t *testing.T) {
	cases := map[string]HostTransport{
		"exit":      {Port: &recExec{res: ports.ExecResult{Stdout: "secret", Stderr: " boom \n", ExitCode: 2}}},
		"truncated": {Port: &recExec{res: ports.ExecResult{Stdout: "half", StdoutTruncated: true}}},
		"port":      {Port: &recExec{err: errors.New("ssh down")}},
		"timeout":   {Port: &recExec{block: true}},
		"unwired":   {},
	}
	for name, tr := range cases {
		out, err := tr.Exec(bg, remoteFence, "x", nil, 30*time.Millisecond)
		if err == nil || out != nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: %q %v", name, out, err)
		}
	}
	local := &recExec{}
	if _, err := (HostTransport{Port: local}).Exec(bg, ports.HostFence{HostID: "local"}, "x", nil, time.Second); err == nil || len(local.calls) != 0 {
		t.Fatalf("the share transport must never run on the local host: %v %v", err, local.calls)
	}
}

type procStream struct {
	cmd *exec.Cmd
	out io.ReadCloser
}

func (p *procStream) Read(b []byte) (int, error) { return p.out.Read(b) }

func (p *procStream) Close() error {
	_ = p.cmd.Process.Kill()
	err := p.out.Close()
	_ = p.cmd.Wait()
	return err
}

type shStreams struct{ started []string }

func (s *shStreams) ExecStream(_ context.Context, f ports.HostFence, cmd string, _ []byte) (io.ReadCloser, error) {
	s.started = append(s.started, string(f.HostID)+"|"+cmd)
	c := exec.Command("/bin/sh", "-c", cmd)
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	return &procStream{cmd: c, out: out}, nil
}

func TestHostTransportStreamCloseInterruptsABlockedRead(t *testing.T) {
	s := &shStreams{}
	tr := HostTransport{Port: &recExec{}, Streams: s}
	rc, err := tr.Stream(bg, remoteFence, "printf hd; exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 2)
	if _, err := io.ReadFull(rc, head); err != nil || string(head) != "hd" {
		t.Fatalf("%q %v", head, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := rc.Read(make([]byte, 8))
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	_ = rc.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the interrupted read must fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not interrupt the read")
	}
	if len(s.started) != 1 || !strings.HasPrefix(s.started[0], "m4p|") {
		t.Fatalf("%v", s.started)
	}
}

func TestHostTransportStreamRefusesWithoutAStreamPortOrOnLocal(t *testing.T) {
	if _, err := (HostTransport{Port: &recExec{}}).Stream(bg, remoteFence, "x", nil); !errors.Is(err, ErrStreamUnsupported) {
		t.Fatalf("%v", err)
	}
	s := &shStreams{}
	if _, err := (HostTransport{Streams: s}).Stream(bg, ports.HostFence{HostID: "local"}, "x", nil); err == nil || len(s.started) != 0 {
		t.Fatalf("%v %v", err, s.started)
	}
}

func TestADownloadOverAStuckStreamIsCutByTheIdleWatchdog(t *testing.T) {
	host := "live-stuck"
	scratch := t.TempDir()
	conn, auth, _, _ := newTestConn(scratch, host)
	conn.IO = HostTransport{Port: &recExec{}, Streams: &shStreams{}}
	script := "printf 'FILE 100\\n'; printf hd; exec sleep 30"
	rc, err := conn.Stream(bg, script, nil)
	if err != nil {
		t.Fatal(err)
	}
	line := make([]byte, len("FILE 100\n")+2)
	if _, err := io.ReadFull(rc, line); err != nil {
		t.Fatal(err)
	}
	f, cc := ioFile(t, host, 100, "hd", &fencedBody{conn: conn, r: rc}, rc)
	done := make(chan error, 1)
	go func() { done <- f.CopyTo(bg, io.Discard, 60*time.Millisecond) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStreamIdle) {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stuck ssh stream kept the download alive")
	}
	retired := make(chan struct{})
	go func() {
		auth.mu.Lock()
		auth.current.Store(false)
		auth.mu.Unlock()
		close(retired)
	}()
	select {
	case <-retired:
	case <-time.After(5 * time.Second):
		t.Fatal("the host could not be retired: the read still holds the authority gate")
	}
	for deadline := time.Now().Add(2 * time.Second); !slotsFree(host) && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if cc.n != 1 || !slotsFree(host) {
		t.Fatalf("closes=%d", cc.n)
	}
}

type fakeFences struct {
	*fakeAuth
	fence *ports.HostFence
	err   error
	asked []ports.HostID
}

func (f *fakeFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	f.asked = append(f.asked, host)
	return f.fence, f.err
}

type fakeLinks struct {
	up   map[string]bool
	path map[string]string
}

func (l fakeLinks) Connected(h string) bool    { return l.up[h] }
func (l fakeLinks) RemotePath(h string) string { return l.path[h] }

func TestConnsBuildAFencedConnFromTheLiveAuthority(t *testing.T) {
	fences := &fakeFences{fakeAuth: newFakeAuth("/home/u"), fence: &ports.HostFence{HostID: "m4p", Generation: 7, Ticket: 2}}
	r := &recExec{res: ports.ExecResult{Stdout: "ok"}}
	c := Conns{Auth: fences, IO: HostTransport{Port: r}, Links: fakeLinks{up: map[string]bool{"m4p": true}, path: map[string]string{"m4p": "/opt/bin"}}, Instance: func() (string, bool) { return "dev", true }}
	conn, ok := c.HostConn(bg, "m4p")
	if !ok || conn.Fence.Generation != 7 || conn.Fence.Ticket != 2 || !conn.IsConnected() || conn.RemotePath() != "/opt/bin" {
		t.Fatalf("%+v %v", conn, ok)
	}
	if inst, has := conn.Instance(); inst != "dev" || !has {
		t.Fatalf("%q %v", inst, has)
	}
	if out, err := conn.ExecTimeout(bg, "true", time.Second); err != nil || string(out) != "ok" || r.calls[0] != "m4p|true" {
		t.Fatalf("%q %v %v", out, err, r.calls)
	}
	fences.current.Store(false)
	if _, err := conn.ExecTimeout(bg, "true", time.Second); err == nil || len(r.calls) != 1 {
		t.Fatalf("a superseded fence must not reach ssh: %v %v", err, r.calls)
	}
	if _, ok := c.HostConn(bg, "local"); ok {
		t.Fatal("local has no share conn")
	}
	fences.fence = nil
	if _, ok := c.HostConn(bg, "gone"); ok {
		t.Fatal("an unknown host has no conn")
	}
	if _, ok := (Conns{}).HostConn(bg, "m4p"); ok {
		t.Fatal("unwired conns must refuse")
	}
}

func TestLiveSiteEnvResolvesLocalAndRemoteSites(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "live-site", MinClaude, false)
	fences := &fakeFences{fakeAuth: f.conn.Auth.(*fakeAuth), fence: &f.conn.Fence}
	env := LiveSiteEnv{Store: e.store, DataDir: e.dataDir, Conns: Conns{Auth: fences, IO: f.conn.IO, Links: fakeLinks{up: map[string]bool{f.name: true}}}}
	if _, err := Resolve(bg, env, "nope"); !errors.Is(err, ErrNotShareBot) {
		t.Fatalf("%v", err)
	}
	if ob, ok := env.LocalOutbox("b1"); !ok || ob != filepath.Join(e.dataDir, "outbox", "b1") {
		t.Fatalf("%q %v", ob, ok)
	}
	if _, ok := env.LocalOutbox("../x"); ok {
		t.Fatal("a bot id that is not alphanumeric has no outbox")
	}
}

type idLookup map[string]map[string]string

func (l idLookup) LocalIdentityEnv(name string) (map[string]string, bool) {
	v, ok := l[name]
	return v, ok
}

type listerFunc func(host, kind string, identity *string, refresh bool) (map[string]any, error)

func (f listerFunc) List(_ context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	return f(host, kind, identity, refresh)
}

func TestLiveIdentitiesAndModelsReachTheirSources(t *testing.T) {
	ids := LiveIdentities{Lookup: idLookup{"cc1": {"CLAUDE_CONFIG_DIR": "/x"}}}
	name := "cc1"
	if env, err := IdentityEnv(bg, ids, &name); err != nil || env["CLAUDE_CONFIG_DIR"] != "/x" {
		t.Fatalf("%v %v", env, err)
	}
	if env := ids.LocalIdentityEnv(bg, "missing"); env == nil || len(env) != 0 {
		t.Fatalf("%v", env)
	}
	var seen []string
	m := LiveModels{Lister: listerFunc(func(host, kind string, identity *string, refresh bool) (map[string]any, error) {
		seen = append(seen, host+"|"+kind)
		if identity == nil || *identity != "cc1" || refresh {
			t.Fatalf("identity=%v refresh=%v", identity, refresh)
		}
		return map[string]any{"models": []any{map[string]any{"id": "claude-opus-5-5"}}}, nil
	})}
	if got := LatestOpus(bg, m, &name); got == "" || len(seen) != 1 || seen[0] != "local|claude" {
		t.Fatalf("%q %v", got, seen)
	}
	if LatestOpus(bg, LiveModels{}, nil) != "opus" {
		t.Fatal("an unwired lister falls back to the alias")
	}
}
