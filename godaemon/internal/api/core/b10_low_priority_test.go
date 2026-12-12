package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnUnreadableBotRowReturnsBadGatewayBeforeSendingLowPriority(t *testing.T) {
	e := newCoreEnv(t)
	if err := e.conn.Close(); err != nil {
		t.Fatal(err)
	}
	f := &slashFake{}
	e.rt.LowPrio = f
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/bots/b1/low-priority", nil)
	r.SetPathValue("id", "b1")
	w := httptest.NewRecorder()
	lowPriorityBot(w, r, e.rt)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"error":"upstream"`) {
		t.Errorf("status=%d body=%s", w.Code, w.Body)
	}
	f.want(t, "")
}
