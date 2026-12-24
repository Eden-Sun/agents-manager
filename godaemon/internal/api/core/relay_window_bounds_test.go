package core

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestRelayWindowOverflowIsLoggedOnceAndRejectedLocally(t *testing.T) {
	for _, tc := range []struct {
		name, seconds string
		notified      bool
	}{
		{"maximum", "9223372036854775807", false},
		{"notification near the calendar limit", "8000000000000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := resolveEnv(t)
			if tc.notified {
				e.exec(t, "INSERT INTO conversations(id,bot_id,created_at) VALUES('cb','b','t')")
				e.exec(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES('reply','cb','web','completed','ok','t')")
				e.request(t, "edge", "plain", "b", "notified", "question", "to_turn_id='reply', notified_at='9999-12-31T23:59:59Z'")
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			t.Setenv("AM_RELAY_FOLLOWUP_SEC", tc.seconds)
			w := e.do(http.MethodGet, "/api/relay-requests?from=plain", "", asPlain)
			if w.Code != http.StatusInternalServerError || w.Body.String() != `{"error":"internal","message":"relay follow-up window is out of range"}` || len(e.up.Seen()) != 0 || len(e.f.followed) != 0 {
				t.Fatalf("status=%d body=%s forwarded=%v followed=%v", w.Code, w.Body, e.up.Seen(), e.f.followed)
			}
			log := logs.String()
			if strings.Count(log, "relay follow-up window is out of range") != 1 || !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "window_sec="+tc.seconds) || tc.notified && !strings.Contains(log, "request=edge") {
				t.Fatalf("unexpected log: %s", log)
			}
		})
	}
}
