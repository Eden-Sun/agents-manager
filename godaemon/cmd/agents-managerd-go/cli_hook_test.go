package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLegacyHookCLIExitsAfterResponseHeaders(t *testing.T) {
	t.Setenv("AM_CHILD_OF", "")
	t.Setenv("AM_HOOK_TOKEN", "fixture-hook-token")
	t.Setenv("AM_GOLDEN_RECORD_DIR", "")
	dataDir := t.TempDir()
	headersSent := make(chan error, 1)
	releaseBody := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			BotID   string `json:"bot_id"`
			Payload struct {
				Event string `json:"hook_event_name"`
			} `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/hook/claude" || body.BotID != "fixture-bot" || body.Payload.Event != "Stop" {
			t.Errorf("hook request = %s %s %+v", r.Method, r.URL.Path, body)
		}
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusOK)
		headersSent <- http.NewResponseController(w).Flush()
		<-releaseBody
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()

	finished := make(chan struct{})
	defer func() {
		close(releaseBody)
		<-finished
	}()
	var code int
	var dispatched bool
	var stdout, stderr bytes.Buffer
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	go func() {
		defer close(finished)
		code, dispatched = dispatch([]string{"hook", "claude", "--bot", "fixture-bot", "--port", strconv.Itoa(port), "--data-dir", dataDir},
			strings.NewReader(`{"hook_event_name":"Stop"}`), &stdout, &stderr)
	}()
	select {
	case err := <-headersSent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hook did not reach the receiver")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("hook waited for the response body after the receiver flushed headers")
	}
	if !dispatched || code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("hook dispatched=%t status=%d stdout=%q stderr=%q", dispatched, code, stdout.String(), stderr.String())
	}
}
