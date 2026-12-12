package schedules

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestBaseSnapshotLockSurvivesACancelledRequest(t *testing.T) {
	configureBase(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/bots/bot-x/base-snapshot", strings.NewReader(""))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", handlerToken)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("lock with a cancelled request = %d %s, want 200", w.Code, w.Body)
	}
	if v := body(t, w.Body.Bytes()); v["session_id"] != "sid-1" {
		t.Fatalf("locked session = %v, want sid-1", v["session_id"])
	}
}
