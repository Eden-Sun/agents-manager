package contract

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const gatewaySecret = "p2-contract-gateway-secret"

var allP2Groups = []string{"lineage", "drafts", "prefs", "readmarks", "ledger", "outbox", "misc"}

type bins struct{ rust, goDaemon, daemonDir string }

func p2Bins(t *testing.T) bins {
	t.Helper()
	b := bins{os.Getenv("AM_P2_RUST_BIN"), os.Getenv("AM_P2_GO_BIN"), os.Getenv("AM_P2_DAEMON_DIR")}
	if b.rust == "" || b.goDaemon == "" || b.daemonDir == "" {
		if os.Getenv("AM_P2_REQUIRE") == "1" {
			t.Fatal("AM_P2_REQUIRE=1 but AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR did not reach the test (a go shim that runs tests elsewhere drops them)")
		}
		t.Skip("AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR unset; see run-p2-contract.sh")
	}
	return b
}

func isolatedEnv(home string, extra ...string) []string {
	return append([]string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home, "AM_GATEWAY_SECRET=" + gatewaySecret}, extra...)
}

func startProcess(t *testing.T, cmd *exec.Cmd, name string) (log string, exited chan struct{}) {
	t.Helper()
	log = filepath.Join(t.TempDir(), name+".log")
	f, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		_ = f.Close()
		close(exited)
	}()
	t.Logf("%s pid %d", name, cmd.Process.Pid)
	return log, exited
}

func waitFor(t *testing.T, exited chan struct{}, log string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		select {
		case <-exited:
			raw, _ := os.ReadFile(log)
			t.Fatalf("process exited early:\n%s", raw)
		case <-time.After(100 * time.Millisecond):
		}
	}
	raw, _ := os.ReadFile(log)
	t.Fatalf("process never became ready:\n%s", raw)
}

func startRust(t *testing.T, b bins) Target {
	t.Helper()
	home := t.TempDir()
	described := filepath.Join(home, "target.json")
	cmd := exec.Command(b.rust, "serve_a_contract_target", "--ignored")
	cmd.Dir = b.daemonDir
	cmd.Env = isolatedEnv(home, "AM_CONTRACT_TARGET="+described, "CARGO_MANIFEST_DIR="+b.daemonDir)
	log, exited := startProcess(t, cmd, "rust")
	t.Cleanup(func() {
		_ = os.Remove(described)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	waitFor(t, exited, log, func() bool { _, err := os.Stat(described); return err == nil })
	target, err := LoadTarget(described)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

type recorder struct {
	mu   sync.Mutex
	seen []string
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.seen
	r.seen = nil
	return out
}

func startGo(t *testing.T, b bins, rust Target, groups []string) (Target, *recorder) {
	t.Helper()
	upstream, err := url.Parse(rust.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	forward := &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme, pr.Out.URL.Host = upstream.Scheme, upstream.Host
	}}
	tap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.seen = append(rec.seen, r.Method+" "+r.URL.Path)
		rec.mu.Unlock()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		r.Header.Set("Idempotency-Key", "contract")
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(tap.Close)
	if err := os.WriteFile(filepath.Join(rust.DataDir, "ui-token"), []byte(rust.UIToken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("db.sqlite3", filepath.Join(rust.DataDir, "agents-manager.sqlite3")); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	_ = l.Close()
	cmd := exec.Command(b.goDaemon, "--port", port, "--data-dir", rust.DataDir, "--upstream", tap.URL)
	cmd.Env = isolatedEnv(rust.Home, "AM_GO_P2_GROUPS="+strings.Join(groups, ","))
	log, exited := startProcess(t, cmd, "go")
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if raw, _ := os.ReadFile(log); strings.Contains(string(raw), "WS emit") {
			t.Errorf("Go daemon reported emit trouble:\n%s", raw)
		} else if t.Failed() {
			t.Logf("Go daemon log:\n%s", raw)
		}
	})
	waitFor(t, exited, log, func() bool {
		res, err := http.Get("http://" + addr + "/api/healthz")
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	rec.take()
	front := rust
	front.BaseURL = "http://" + addr
	return front, rec
}

type reply struct {
	status int
	body   []byte
}

func send(t *testing.T, target Target, c Case) reply {
	t.Helper()
	req, err := request(target, c)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "contract")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s %s: %v", c.Principal, c.Method, c.Target, err)
	}
	defer res.Body.Close()
	var body []byte
	if res.StatusCode != http.StatusSwitchingProtocols {
		if body, err = io.ReadAll(io.LimitReader(res.Body, 1<<22)); err != nil {
			t.Fatalf("%s %s %s: %v", c.Principal, c.Method, c.Target, err)
		}
	}
	return reply{res.StatusCode, body}
}

func denial(r reply) string {
	if r.status < 400 {
		return fmt.Sprint(r.status)
	}
	var body struct {
		Error  any `json:"error"`
		Reason any `json:"reason"`
	}
	_ = json.Unmarshal(r.body, &body)
	return fmt.Sprintf("%d error=%v reason=%v", r.status, body.Error, body.Reason)
}

type events struct {
	mu   sync.Mutex
	seen []string
	last time.Time
}

func (e *events) settle() []string {
	deadline := time.Now().Add(20 * time.Second)
	for {
		e.mu.Lock()
		quiet := time.Since(e.last) > 1500*time.Millisecond
		out := slices.Clone(e.seen)
		e.mu.Unlock()
		if quiet || time.Now().After(deadline) {
			return out
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func listen(t *testing.T, target Target) *events {
	t.Helper()
	u, err := url.Parse(target.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	fmt.Fprintf(conn, "GET /ws?token=%s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", url.QueryEscape(target.UIToken), u.Host)
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("websocket handshake with %s: %v %v", u.Host, err, res)
	}
	e := &events{last: time.Now()}
	go func() {
		var message []byte
		for {
			var head [2]byte
			if _, err := io.ReadFull(br, head[:]); err != nil {
				return
			}
			size := uint64(head[1] & 0x7f)
			switch size {
			case 126:
				var ext [2]byte
				if _, err := io.ReadFull(br, ext[:]); err != nil {
					return
				}
				size = uint64(binary.BigEndian.Uint16(ext[:]))
			case 127:
				var ext [8]byte
				if _, err := io.ReadFull(br, ext[:]); err != nil {
					return
				}
				size = binary.BigEndian.Uint64(ext[:])
			}
			payload := make([]byte, size)
			if _, err := io.ReadFull(br, payload); err != nil {
				return
			}
			if opcode := head[0] & 0x0f; opcode > 1 {
				continue
			}
			message = append(message, payload...)
			if head[0]&0x80 == 0 {
				continue
			}
			var kind struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(message, &kind)
			if kind.Type != "ping" {
				e.mu.Lock()
				e.seen = append(e.seen, string(message))
				e.last = time.Now()
				e.mu.Unlock()
			}
			message = nil
		}
	}()
	return e
}
