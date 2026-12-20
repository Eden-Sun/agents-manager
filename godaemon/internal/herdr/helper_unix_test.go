//go:build unix

package herdr

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func fakeServer(t *testing.T, handle func(conn net.Conn, req fakeReq)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "herdr-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadString('\n')
				if err != nil {
					return
				}
				var req fakeReq
				if err := json.Unmarshal([]byte(line), &req); err != nil {
					return
				}
				handle(conn, req)
			}()
		}
	}()
	return path
}
