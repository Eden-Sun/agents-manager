package composer

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func paneServer(t *testing.T, reply func(format any) map[string]any) (string, *[]any) {
	t.Helper()
	dir, err := os.MkdirTemp("", "composer-sock")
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
	var mu sync.Mutex
	formats := []any{}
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
				var req struct {
					ID     string         `json:"id"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal([]byte(line), &req) != nil {
					return
				}
				mu.Lock()
				formats = append(formats, req.Params["format"])
				mu.Unlock()
				out := reply(req.Params["format"])
				out["id"] = req.ID
				b, _ := json.Marshal(out)
				conn.Write(append(b, '\n'))
			}()
		}
	}()
	return path, &formats
}

func readResult(format, text string, truncated bool) map[string]any {
	return map[string]any{"result": map[string]any{"type": "read", "read": map[string]any{
		"pane_id": "p1", "source": "visible", "format": format, "text": text, "revision": 7, "truncated": truncated}}}
}

func TestReadStyledSnapshotKeepsTheWholeAnsiRead(t *testing.T) {
	t.Parallel()
	sock, formats := paneServer(t, func(any) map[string]any { return readResult("ansi", "\x1b[1mx\x1b[0m", true) })
	r, err := ReadStyledSnapshot(herdr.NewClient(sock), "p1", "visible", 200)
	if err != nil {
		t.Fatal(err)
	}
	want := herdr.PaneRead{PaneID: "p1", Source: "visible", Format: "ansi", Text: "\x1b[1mx\x1b[0m", Revision: 7, Truncated: true}
	if r != want || len(*formats) != 1 || (*formats)[0] != "ansi" {
		t.Fatalf("got %+v formats %v", r, *formats)
	}
	text, err := ReadStyled(herdr.NewClient(sock), "p1", "visible", 200)
	if err != nil || text != want.Text {
		t.Fatalf("ReadStyled = %q, %v", text, err)
	}
}

func TestReadStyledSnapshotFallsBackToThePlainReadOnlyWhenAnsiIsUnsupported(t *testing.T) {
	t.Parallel()
	sock, formats := paneServer(t, func(format any) map[string]any {
		if format == "ansi" {
			return map[string]any{"error": map[string]string{"code": "invalid_params", "message": "unknown format"}}
		}
		return readResult("text", "plain", false)
	})
	r, err := ReadStyledSnapshot(herdr.NewClient(sock), "p1", "visible", 200)
	if err != nil || r.Format != "text" || r.Text != "plain" || r.Revision != 7 {
		t.Fatalf("got %+v, %v", r, err)
	}
	if len(*formats) != 2 || (*formats)[0] != "ansi" || (*formats)[1] != nil {
		t.Fatalf("formats %v", *formats)
	}
	other, _ := paneServer(t, func(any) map[string]any {
		return map[string]any{"error": map[string]string{"code": "pane_not_found", "message": "no such pane"}}
	})
	if _, err := ReadStyledSnapshot(herdr.NewClient(other), "p1", "visible", 200); err == nil {
		t.Fatal("a non-format error must not fall back")
	}
}
