package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
)

func daemonCall(t *testing.T, h http.Handler, method, path string, header map[string]string, body any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	r.Host, r.RemoteAddr = "127.0.0.1:7791", "127.0.0.1:40000"
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestAHookReachesBotStatusAndNothingOutlivesTheShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := shadowCore(t, func(o *options) { o.shadowRun, o.serveAPI = true, true })
		if c.events.runtime == nil || len(pendingEventInputs)+len(pendingStatusInputs) != 0 {
			t.Fatalf("the events runtime is not there: pending %v %v", pendingEventInputs, pendingStatusInputs)
		}
		if err := c.start(t.Context()); err != nil {
			t.Fatal(err)
		}
		seedRunningBot(t, c)
		synctest.Wait()
		rx := c.bus.Subscribe()
		h := shadowHandler(fstest.MapFS{"index.html": {Data: []byte("<html>")}}, c.state.Startup.IsReady)
		hook := func(payload map[string]any) any {
			t.Helper()
			code, out := daemonCall(t, h, http.MethodPost, "/hook/claude", map[string]string{"X-AM-Bot-Token": "tok"}, map[string]any{
				"bot_id": "b1", "run_id": "r1", "provider": "claude", "received_at": "2000-01-01T00:00:00.000Z", "payload": payload,
			})
			if code != http.StatusOK {
				t.Fatalf("hook = %d %v", code, out)
			}
			return out["stored"]
		}
		statuses := func(within time.Duration) int {
			t.Helper()
			ctx, stop := context.WithTimeout(t.Context(), within)
			defer stop()
			n := 0
			for {
				ev, err := rx.Recv(ctx)
				if err != nil {
					return n
				}
				if ev.Kind != botstatus.Kind {
					continue
				}
				var got map[string]any
				if err := json.Unmarshal(ev.Data(), &got); err != nil || got["bot_id"] != "b1" {
					t.Fatalf("bot_status = %s (%v)", ev.Data(), err)
				}
				n++
			}
		}
		prompt := map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "prompt": "hello", "cwd": "/p"}
		if stored := hook(prompt); stored != true {
			t.Fatalf("stored = %v", stored)
		}
		if statuses(time.Second) == 0 {
			t.Error("no bot_status within a second of the prompt hook")
		}
		turn := func() (status string) {
			t.Helper()
			err := c.conn.QueryRowContext(t.Context(), "SELECT group_concat(t.status) FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = 'b1'").Scan(&status)
			if err != nil {
				t.Fatal(err)
			}
			return status
		}
		if got := turn(); got != "in_flight" {
			t.Errorf("turns after the prompt hook = %q", got)
		}
		if stored := hook(prompt); stored != false {
			t.Errorf("the same hook again: stored = %v", stored)
		}
		hook(map[string]any{"hook_event_name": "Stop", "session_id": "s1", "last_assistant_message": "done", "cwd": "/p"})
		if statuses(time.Second) == 0 {
			t.Error("no bot_status within a second of the stop hook")
		}
		if got := turn(); got != "completed" {
			t.Errorf("turns after the stop hook = %q", got)
		}
		rx.Close()
		if left := c.shutdown(nil); len(left) != 0 {
			t.Fatalf("still running after shutdown: %v", left)
		}
	})
}
