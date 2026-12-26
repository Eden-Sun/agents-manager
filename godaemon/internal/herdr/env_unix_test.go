//go:build unix

package herdr

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvIsNeverSentAsNull(t *testing.T) {
	dir, err := os.MkdirTemp("", "herdr-env")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	lines := make(chan string, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			lines <- line
			var req fakeReq
			_ = json.Unmarshal([]byte(line), &req)
			pane := map[string]any{"pane_id": "p2", "workspace_id": "w1", "tab_id": "t1"}
			replyOK(conn, req.ID, map[string]any{"workspace": map[string]any{"workspace_id": "w1"}, "root_pane": pane, "pane": pane})
			conn.Close()
		}
	}()
	c := NewClient(ln.Addr().String())
	calls := map[string]func(env any) error{
		"workspace.create": func(env any) error { _, _, err := c.WorkspaceCreate("/tmp", "x", env); return err },
		"tab.create":       func(env any) error { _, err := c.TabCreate("w1", "/tmp", "x", env); return err },
		"pane.split":       func(env any) error { _, err := c.PaneSplit("p1", "right", "/tmp", env); return err },
	}
	envs := []struct {
		name string
		env  any
		want string
	}{
		{"nil", nil, `"env":{}`},
		{"nil string map", map[string]string(nil), `"env":{}`},
		{"nil any map", map[string]any(nil), `"env":{}`},
		{"nil pointer", (*map[string]string)(nil), `"env":{}`},
		{"empty", map[string]string{}, `"env":{}`},
		{"filled", map[string]string{"A": "b"}, `"env":{"A":"b"}`},
	}
	for method, call := range calls {
		for _, e := range envs {
			if err := call(e.env); err != nil {
				t.Fatalf("%s %s: %v", method, e.name, err)
			}
			if line := <-lines; !strings.Contains(line, `"method":"`+method+`"`) || !strings.Contains(line, e.want) {
				t.Errorf("%s %s: sent %s", method, e.name, line)
			}
		}
	}
}
