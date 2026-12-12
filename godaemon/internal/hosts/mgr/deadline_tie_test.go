//go:build unix

package mgr

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

type lagCtx struct {
	context.Context
	deadline time.Time
}

func (c lagCtx) Deadline() (time.Time, bool) { return c.deadline, true }

func (c lagCtx) Err() error { return nil }

func TestAVersionProbeCutShortAtItsDeadlineKeepsTheLastPong(t *testing.T) {
	sock, ln := listenUnix(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	var accepted atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if accepted.Add(1) == 1 {
				go servePing(conn)
				continue
			}
			go func(c net.Conn) {
				defer c.Close()
				<-hold
			}(conn)
		}
	}()
	m, rec := newTestManagerWith(t, false, sock, false)
	client := m.Client(hosts.LocalHost)
	if _, err := client.PingContext(context.Background()); err != nil {
		t.Fatalf("first ping: %v", err)
	}
	fence, err := m.Authority().Fence(context.Background(), hosts.LocalHost)
	if err != nil || fence == nil {
		t.Fatalf("local fence: %v", err)
	}
	cache := cliCache{hosts.LocalHost: str("herdr 0.8.2")}
	ctx := lagCtx{Context: context.Background(), deadline: time.Now().Add(100 * time.Millisecond)}
	if m.RefreshVersion(ctx, hosts.LocalHost, *fence, str("herdr 0.9.1"), cache) {
		t.Fatal("a probe cut short by its deadline reports a change")
	}
	if _, ok := client.LastPong(); !ok {
		t.Fatal("a probe cut short by its deadline cleared the last pong")
	}
	if rec.count(func(r *recorder) int { return r.changed }) != 0 {
		t.Fatal("a probe cut short by its deadline pushed host_changed")
	}
}
