package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func serveFakeHerdrPings(conn net.Conn, pings *atomic.Int32) {
	defer conn.Close()
	sc := bufio.NewScanner(conn)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		reply := map[string]any{"id": req.ID, "error": map[string]any{"code": "fake", "message": "fake herdr has no reply for " + req.Method}}
		if req.Method == "ping" {
			pings.Add(1)
			reply = map[string]any{"id": req.ID, "result": map[string]any{"version": "0.8.2", "protocol": 20}}
		}
		raw, err := json.Marshal(reply)
		if err != nil {
			return
		}
		if _, err := conn.Write(append(raw, '\n')); err != nil {
			return
		}
	}
}

func TestLiveHerdrVersionRefreshPingsTheConfiguredSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("herdr session socket is a named pipe on Windows (WP3/WP5), not a unix socket")
	}
	opts := liveFixture(t)
	home, err := os.MkdirTemp("", "agmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	sock := herdr.SessionSocket(home, "agents-manager")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var pings atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeHerdrPings(conn, &pings)
		}
	}()
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.shutdown(nil) })
	before := pings.Load()
	c.hostEventInputs().RefreshHerdrVersion(context.Background(), "local")
	if pings.Load() == before {
		t.Fatal("herdr version refresh did not ping the configured session")
	}
}
