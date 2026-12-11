//go:build unix

package mgr

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func listenUnix(t *testing.T) (string, net.Listener) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mgrc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return sock, ln
}

func TestAVersionPingCutShortByItsContextNeverRecordsTheLatePong(t *testing.T) {
	for _, c := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		stop bool
	}{
		{"cancel", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, true},
		{"deadline", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 100*time.Millisecond)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sock, ln := listenUnix(t)
			asked := make(chan struct{})
			release := make(chan struct{})
			answered := make(chan struct{})
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				defer close(answered)
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				var req struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal([]byte(line), &req)
				close(asked)
				<-release
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"version": "0.9.1", "protocol": 22}})
				_, _ = conn.Write(append(b, '\n'))
			}()
			m, rec := newTestManagerWith(t, false, sock, false)
			fence, err := m.Authority().Fence(context.Background(), hosts.LocalHost)
			if err != nil || fence == nil {
				t.Fatalf("local fence: %v", err)
			}
			cache := cliCache{hosts.LocalHost: str("herdr 0.8.2")}
			ctx, cancel := c.ctx()
			defer cancel()
			returned := make(chan bool, 1)
			go func() { returned <- m.RefreshVersion(ctx, hosts.LocalHost, *fence, str("herdr 0.9.1"), cache) }()
			<-asked
			if c.stop {
				cancel()
			}
			select {
			case changed := <-returned:
				if changed {
					t.Fatal("a cut-short probe reports no change")
				}
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("the probe must stop at its context while the ping is still in flight")
			}
			close(release)
			<-answered
			if _, ok := m.Client(hosts.LocalHost).LastPong(); ok {
				t.Fatal("a pong that arrives after the probe stopped must not be recorded")
			}
			if got := cache[hosts.LocalHost]; got == nil || *got != "herdr 0.8.2" {
				t.Fatalf("cached CLI version %v", got)
			}
			if rec.count(func(r *recorder) int { return r.changed }) != 0 {
				t.Fatal("a cut-short probe pushes no host_changed")
			}
		})
	}
}

func TestReplayLocalReconnectAnswersTheFixedErrorWithoutProbing(t *testing.T) {
	sock, ln := listenUnix(t)
	var conns atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go servePing(conn)
		}
	}()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	rec := &recorder{}
	m, err := New(Config{Auth: auth, Exec: &denyExec{}, SSH: &countingSSH{mode: ports.ModeReplay}, Local: herdr.NewClient(sock), Hooks: rec,
		Slug: "replayl-" + strconv.Itoa(os.Getpid()), HasSlug: true})
	if err != nil {
		t.Fatal(err)
	}
	if connected, msg, ok := m.Reconnect(context.Background(), hosts.LocalHost); !ok || connected || msg != ReplayError {
		t.Fatalf("local reconnect %v %q %v", connected, msg, ok)
	}
	if _, err := herdr.NewClient(sock).Ping(); err != nil {
		t.Fatal(err)
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("replay local reconnect probed herdr: %d connections before the check's own", n-1)
	}
	if n := rec.count(func(r *recorder) int { return r.changed + len(r.local) }); n != 0 {
		t.Fatalf("replay local reconnect fired %d hooks", n)
	}
}
