package peers

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrport"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hungPeerRoute struct{ client *herdr.Client }

func (r hungPeerRoute) HostClient(host ports.HostID) (*herdr.Client, bool) {
	return r.client, host == "box"
}
func (r hungPeerRoute) SessionClient(host ports.HostID, session ports.SessionID) (*herdr.Client, bool) {
	return r.client, host == "box" && session == "main"
}

func TestPeerFenceTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	auth := hostauth.New(t.TempDir(), hostauth.Hooks{})
	auth.Apply([]hosts.HostCfg{{Name: "box"}})
	before, err := auth.CurrentFence(t.Context(), "box")
	if err != nil || before == nil {
		t.Fatalf("initial fence: %v %v", before, err)
	}
	d := Deps{Hosts: auth, Agents: &herdrport.Port{Authority: auth, Routes: hungPeerRoute{herdr.NewClient(path)}}}
	session, pane := "main", "p1"
	status := make(chan bool, 1)
	start := time.Now()
	go func() {
		_, ok := d.liveStatus(t.Context(), "box", &db.Run{HerdrSession: &session, PaneID: &pane})
		status <- ok
	}()
	if err := ln.SetDeadline(start.Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(start.Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	var req struct{ Method string }
	if err != nil || json.Unmarshal(line, &req) != nil || req.Method != "agent.get" {
		t.Fatalf("agent.get: %s %v", line, err)
	}
	reconnected := make(chan bool, 1)
	go func() { next, ok := auth.Reconnect("box"); reconnected <- ok && next.Generation != before.Generation }()
	select {
	case ok := <-status:
		if ok || time.Since(start) < 2*time.Second {
			t.Fatal("status returned before timeout or reported success")
		}
	case <-reconnected:
		t.Fatal("host changed during the fenced RPC")
	case <-time.After(time.Until(start.Add(3 * time.Second))):
		t.Fatal("status blocked on agent.get")
	}
	select {
	case ok := <-reconnected:
		if !ok {
			t.Fatal("host generation did not advance")
		}
	case <-time.After(time.Until(start.Add(16 * time.Second))):
		t.Fatal("agent.get kept the host fence past its 15s RPC budget")
	}
}
