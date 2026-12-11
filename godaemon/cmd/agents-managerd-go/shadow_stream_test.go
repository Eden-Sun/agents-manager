package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestTheShadowListenerNeverUpgradesTheShellStream(t *testing.T) {
	srv := httptest.NewServer(shadowHandler(fstest.MapFS{"index.html": {Data: []byte("ui")}}, func() bool { return true }))
	defer srv.Close()
	for _, path := range []string{
		"/api/hosts/local/shells/w1:p1/stream",
		"/api/hosts/local/shells/w1%3Ap1/stream",
		"/api/hosts/m4p/shells/w2:p3/stream?source=visible&format=ansi",
	} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		fmt.Fprintf(conn, "GET %s%stoken=live-ui-token HTTP/1.1\r\nHost: 127.0.0.1\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", path, sep)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		_ = conn.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != shadowUnwiredBody {
			t.Errorf("%s: 影子監聽器不開推送串流（不起 observe、不讀 pane）: %d %s", path, resp.StatusCode, body)
		}
	}
}
