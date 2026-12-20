package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type liveShareListener struct {
	core   *core
	addr   string
	cancel context.CancelFunc
	done   <-chan struct{}
}

func liveShareStart(t *testing.T, listen string) (*liveShareListener, error) {
	t.Helper()
	c := shadowCore(t, nil)
	c.opts.mode = ports.ModeLive
	live := newRuntimeSet(c)
	keepLiveHTTPOffline(c)
	c.rt.Mode = live.Mode
	c.rt.HostExec = live.HostExec
	c.rt.LocalFS = live.LocalFS
	if err := wireShare(c); err != nil {
		t.Fatal(err)
	}
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{listen: &listen}, true }
	actualListen := c.outbound.listen
	bound := make(chan error, 1)
	c.outbound.listen = func(ctx context.Context, addr netip.AddrPort, loopback bool) (net.Listener, error) {
		ln, err := actualListen(ctx, addr, loopback)
		bound <- err
		return ln, err
	}
	loop := c.loops[len(c.loops)-3]
	if loop.name != "share-portal-listener" {
		t.Fatal(loop.name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); loop.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("share listener did not shut down")
		}
	})
	select {
	case err := <-bound:
		return &liveShareListener{c, listen, cancel, done}, err
	case <-time.After(5 * time.Second):
		t.Fatal("share listener did not report bind result")
		return nil, nil
	}
}

func liveShareGet(t *testing.T, addr, path string) (int, string) {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://" + addr + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func TestLiveShareListenerServesRevokesAndKeepsFileBoundaries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shared folders answer unsupported_on_windows on Windows (WP7a)")
	}
	address := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s, err := liveShareStart(t, address)
	if err != nil {
		t.Fatal(err)
	}
	c := s.core
	ws := t.TempDir()
	token := shareBotOn(t, c, "syntheticshare", "synthetic-project", "local", ws)
	outbox := filepath.Join(c.shadowRoot, "outbox", "syntheticshare")
	if err := os.MkdirAll(outbox, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outbox, "public.txt"), []byte("synthetic-public"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(ws, "private.txt")
	if err := os.WriteFile(outside, []byte("synthetic-private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(outbox, "link.txt")); err != nil {
		t.Fatal(err)
	}
	page := "/s/" + token
	status, body := liveShareGet(t, address, page)
	if status != http.StatusOK || !strings.Contains(strings.ToLower(body), "<html") {
		t.Fatalf("valid page: %d", status)
	}
	if strings.Contains(body, "分享頁還沒打包") {
		t.Log("share HTML assets are not embedded in this test build")
	}
	for _, path := range []string{"/", "/index.html", "/api/state", "/api/bots", "/assets/index.html"} {
		if status, _ := liveShareGet(t, address, path); status != http.StatusNotFound {
			t.Errorf("%s: %d", path, status)
		}
	}
	if status, body := liveShareGet(t, address, page+"/api/files/public.txt"); status != http.StatusOK || body != "synthetic-public" {
		t.Fatalf("public file: %d %q", status, body)
	}
	for path, want := range map[string]int{page + "/api/files/link.txt": http.StatusServiceUnavailable, page + "/api/files/..%2Fprivate.txt": http.StatusNotFound} {
		if status, body := liveShareGet(t, address, path); status != want || strings.Contains(body, "synthetic-private") {
			t.Errorf("file boundary: %d %q", status, body)
		}
	}
	next, err := sharecore.RotateShare(context.Background(), c.store, "syntheticshare")
	if err != nil || next == nil {
		t.Fatal("rotation failed", err)
	}
	if status, _ := liveShareGet(t, address, page); status != http.StatusNotFound {
		t.Fatalf("old page after rotation: %d", status)
	}
	if status, _ := liveShareGet(t, address, "/s/"+*next); status != http.StatusOK {
		t.Fatalf("new page: %d", status)
	}
	if removed, err := sharecore.DisableShare(context.Background(), c.store, "syntheticshare"); err != nil || !removed {
		t.Fatal("disable failed", err)
	}
	if status, _ := liveShareGet(t, address, "/s/"+*next); status != http.StatusNotFound {
		t.Fatalf("disabled page: %d", status)
	}
}

func TestLiveShareListenerReportsPortCollision(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	address := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	first, err := liveShareStart(t, address)
	if err != nil {
		t.Fatal(err)
	}
	second, err := liveShareStart(t, address)
	var op *net.OpError
	if !errors.As(err, &op) {
		t.Fatalf("bind conflict: %v", err)
	}
	second.cancel()
	select {
	case <-second.done:
	case <-time.After(5 * time.Second):
		t.Fatal("failed listener did not stop")
	}
	first.cancel()
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("first listener did not stop")
	}
	if !strings.Contains(logs.String(), "share portal not started: bind failed") {
		t.Fatal("missing bind error log")
	}
}
