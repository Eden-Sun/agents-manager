//go:build unix

package admin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fakeSSH = `#!/bin/sh
printf '%s\n' "$@" >> "$FAKE_SSH_LOG"
export HOME="$FAKE_SSH_HOME" TMPDIR="$FAKE_SSH_HOME"
for a; do last=$a; done
if [ "$last" = "-s" ]; then exec /bin/sh -s; fi
eval "$last"
`

const fakeSSHDown = `#!/bin/sh
echo "ssh: connect to host gpu port 22: Connection refused" >&2
exit 255
`

type sshWorld struct {
	conn    *FencedConn
	auth    *fakeAuth
	home    string
	log     string
	current *uint64
}

func newSSHWorld(t *testing.T, body string, tune func(*hostexec.Config)) sshWorld {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "fake-sshd")
	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("FAKE_SSH_LOG", log)
	t.Setenv("FAKE_SSH_HOME", home)
	gen := uint64(1)
	cfg := hostexec.Config{
		Local:     localfs.New(),
		SSHBinary: bin,
		Resolve: func(host ports.HostID) (hostexec.HostEntry, bool) {
			if host != "gpu" {
				return hostexec.HostEntry{}, false
			}
			return hostexec.HostEntry{Generation: gen, Cfg: hosts.HostCfg{Name: "gpu", SSH: "u@gpu"}}, true
		},
	}
	if tune != nil {
		tune(&cfg)
	}
	auth := newFakeAuth(home)
	info := &fakeInfo{}
	info.connected.Store(true)
	conn := &FencedConn{Fence: ports.HostFence{HostID: "gpu", Generation: 1}, Auth: auth, IO: SSHTransport{Port: hostexec.New(cfg)}, Info: info}
	return sshWorld{conn: conn, auth: auth, home: home, log: log, current: &gen}
}

func kindOf(err error) ports.PortErrorKind {
	var pe *ports.PortError
	if errors.As(err, &pe) {
		return pe.Kind
	}
	return ""
}

func TestSSHTransportExecPipesTheScriptIntoShellS(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	out, err := w.conn.ExecTimeout(bg, `printf '%s' "$HOME"`, time.Second*10)
	if err != nil || string(out) != w.home {
		t.Fatalf("out=%q err=%v", out, err)
	}
	log, _ := os.ReadFile(w.log)
	if !strings.HasSuffix(string(log), "u@gpu\n/bin/sh\n-s\n") {
		t.Fatalf("script must go over stdin to /bin/sh -s: %q", log)
	}
}

func TestSSHTransportExecStdinPutsTheScriptInArgvAndDataOnStdin(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	data := bytes.Repeat([]byte{1}, 300_000)
	out, err := w.conn.ExecStdin(bg, "wc -c | tr -d ' '", data, time.Second*10)
	if err != nil || strings.TrimSpace(string(out)) != "300000" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	log, _ := os.ReadFile(w.log)
	if !strings.HasSuffix(string(log), "u@gpu\n/bin/sh -c "+hosts.SHQuote("wc -c | tr -d ' '")+"\n") {
		t.Fatalf("argv: %q", log)
	}
}

func TestSSHTransportFailuresCarryStderr(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	_, err := w.conn.ExecTimeout(bg, "echo boom >&2; exit 3", time.Second*10)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "exit status: 3") || kindOf(err) != ports.PortFailed {
		t.Fatalf("err=%v kind=%v", err, kindOf(err))
	}
	_, err = w.conn.ExecStdin(bg, "exit 4", []byte("x"), time.Second*10)
	if err == nil || !strings.Contains(err.Error(), "no stderr") {
		t.Fatalf("err=%v", err)
	}
}

func TestSSHTransportUnreachableHostIsUnavailable(t *testing.T) {
	w := newSSHWorld(t, fakeSSHDown, nil)
	_, err := w.conn.ExecTimeout(bg, "true", time.Second*10)
	if kindOf(err) != ports.PortUnavailable || !strings.Contains(err.Error(), "Connection refused") {
		t.Fatalf("err=%v kind=%v", err, kindOf(err))
	}
	if _, err := ResolveFolder(bg, w.conn, "/x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("callers classify transport failures as unavailable: %v", err)
	}
}

func TestSSHTransportTimeoutIsPerCallNotThePortDefault(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, func(c *hostexec.Config) { c.DefaultTimeout = 50 * time.Millisecond })
	out, err := w.conn.ExecTimeout(bg, "sleep 0.3; printf ok", 5*time.Second)
	if err != nil || string(out) != "ok" {
		t.Fatalf("a longer per-call timeout must not be cut to the port default: %q %v", out, err)
	}
	started := time.Now()
	_, err = w.conn.ExecTimeout(bg, "sleep 30", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err=%v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("timeout took %v", time.Since(started))
	}
}

func TestSSHTransportOutputIsNotCappedAtTheShortPortLimit(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, func(c *hostexec.Config) { c.MaxOutput = 1024 })
	out, err := w.conn.ExecTimeout(bg, "head -c 100000 /dev/zero", 10*time.Second)
	if err != nil || len(out) != 100000 {
		t.Fatalf("len=%d err=%v", len(out), err)
	}
}

func TestSSHTransportRefusesAStaleSessionBeforeRunning(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	*w.current = 2
	if _, err := w.conn.IO.Exec(bg, w.conn.Fence, "true", nil, time.Second); kindOf(err) != ports.PortConflict {
		t.Fatalf("exec: %v", err)
	}
	if _, err := w.conn.IO.Stream(bg, w.conn.Fence, "true", nil); kindOf(err) != ports.PortConflict {
		t.Fatalf("stream: %v", err)
	}
	if _, err := os.Stat(w.log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran: %v", err)
	}
	*w.current = 1
	w.auth.current.Store(false)
	if _, err := w.conn.Stream(bg, "true", nil); err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("fenced stream: %v", err)
	}
	if _, err := os.Stat(w.log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran: %v", err)
	}
}

func TestSSHTransportNilPortIsNotWired(t *testing.T) {
	var tr SSHTransport
	if _, err := tr.Exec(bg, ports.HostFence{HostID: "gpu"}, "true", nil, time.Second); !errors.Is(err, errConnNotWired) {
		t.Fatal(err)
	}
	if rc, err := tr.Stream(bg, ports.HostFence{HostID: "gpu"}, "true", nil); rc != nil || !errors.Is(err, errConnNotWired) {
		t.Fatal(rc, err)
	}
}

func TestSSHTransportDownloadStreamsTheWholeFile(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	ob := filepath.Join(w.home, ".config/agents-manager/outbox/my-bot")
	if err := os.MkdirAll(ob, 0o700); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	if err := os.WriteFile(filepath.Join(ob, "big.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	site := &RemoteSite{Conn: w.conn, Host: "gpu", Home: w.home, Root: filepath.Join(w.home, ".config/agents-manager"), Workspace: w.home, Outbox: ob}
	f, err := site.OutboxStream(bg, "big.bin", 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rest, err := io.ReadAll(io.LimitReader(f.Body, int64(f.Len)-int64(len(f.Head))))
	if err != nil {
		t.Fatal(err)
	}
	if got := append(append([]byte(nil), f.Head...), rest...); f.Len != uint64(len(data)) || !bytes.Equal(got, data) {
		t.Fatalf("len=%d got %d bytes", f.Len, len(got))
	}
}

func TestSSHTransportCloseFreesTheAuthorityGateHeldByABlockedRead(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	rc, err := w.conn.Stream(bg, "printf x; exec sleep 30", []byte{})
	if err != nil {
		t.Fatal(err)
	}
	body := &fencedBody{conn: w.conn, r: rc}
	if n, err := body.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("first read %d %v", n, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := body.Read(make([]byte, 16))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	retired := make(chan struct{})
	go func() {
		w.auth.mu.Lock()
		w.auth.current.Store(false)
		w.auth.mu.Unlock()
		close(retired)
	}()
	select {
	case <-retired:
		t.Fatal("retire must wait while a Read holds the gate")
	case <-time.After(100 * time.Millisecond):
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("interrupted read must fail: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not interrupt the Read")
	}
	select {
	case <-retired:
	case <-time.After(5 * time.Second):
		t.Fatal("retire still blocked after Close")
	}
}

func TestSSHTransportStreamContextCancelEndsTheDownload(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	ctx, cancel := context.WithCancel(bg)
	rc, err := w.conn.Stream(ctx, "printf x; exec sleep 30", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := rc.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err = io.ReadAll(rc)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestSSHTransportExecRefusesTheLocalHostWithoutStartingAProcess(t *testing.T) {
	w := newSSHWorld(t, fakeSSH, nil)
	tr := w.conn.IO.(SSHTransport)
	marker := filepath.Join(t.TempDir(), "ran")
	local := ports.HostFence{HostID: hostexec.LocalHost}
	for _, stdin := range [][]byte{nil, []byte("data")} {
		_, err := tr.Exec(bg, local, "touch "+hosts.SHQuote(marker), stdin, time.Second)
		if kindOf(err) != ports.PortInvalidInput || !strings.Contains(err.Error(), "local host") {
			t.Fatalf("stdin=%q: err=%v kind=%v", stdin, err, kindOf(err))
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a local fence ran the script on the daemon host: %v", err)
	}
	if _, err := os.Stat(w.log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ssh ran for a local fence: %v", err)
	}
}

func TestSSHTransportStalledScriptWriteIsBoundedByTheExecTimeout(t *testing.T) {
	w := newSSHWorld(t, "#!/bin/sh\nsleep 30\n", nil)
	script := "# " + strings.Repeat("x", 8<<20) + "\n"
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := w.conn.IO.Exec(bg, w.conn.Fence, script, nil, 500*time.Millisecond)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a stalled script write must be bounded by the exec timeout, not hang")
	}
	if time.Since(started) > 25*time.Second {
		t.Fatalf("took %v", time.Since(started))
	}
}
