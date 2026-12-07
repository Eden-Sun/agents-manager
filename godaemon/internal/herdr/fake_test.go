package herdr

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

type fakeReq struct {
	ID     string         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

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

func writeLine(conn net.Conn, v any) {
	b, _ := json.Marshal(v)
	conn.Write(append(b, '\n'))
}

func replyOK(conn net.Conn, id string, result any) {
	writeLine(conn, map[string]any{"id": id, "result": result})
}

func replyErr(conn net.Conn, id, code, message string) {
	writeLine(conn, map[string]any{"id": id, "error": map[string]string{"code": code, "message": message}})
}
