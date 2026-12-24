package supapi

import (
	"net/http"
	"testing"
)

func TestX12SupervisorQueryDuplicatesAreRefusedHereNotForwarded(t *testing.T) {
	_, up := routedEnv(t)
	user := http.Header{}
	user.Set("X-AM-Token", routeUIToken)
	cases := []struct{ path, key string }{
		{"/api/supervisor/inbox?all=1&all=0", "all"},
		{"/api/supervisor/inbox?role=patrol&role=responder", "role"},
		{"/api/supervisor/inbox?limit=1&limit=2", "limit"},
		{"/api/supervisor/maintenance/safety?exclude=a&exclude=b", "exclude"},
		{"/api/supervisor/maintenance/safety?approval=a&approval=b", "approval"},
		{"/api/supervisor/maintenance/safety?owner=a&owner=b", "owner"},
	}
	for _, c := range cases {
		w := send(http.MethodGet, c.path, "", user)
		want := `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`" + c.key + "`" + `"}`
		if w.Code != http.StatusBadRequest || w.Body.String() != want {
			t.Errorf("%s: got %d %s, want 400 %s", c.path, w.Code, w.Body, want)
		}
	}
	if w := send(http.MethodGet, "/api/supervisor/inbox?zzz=1&zzz=2", "", user); w.Code != http.StatusOK {
		t.Errorf("an unknown duplicated key must be ignored, got %d %s", w.Code, w.Body)
	}
	if len(up.Seen()) != 0 {
		t.Errorf("the refused duplicates reached no Go handler: %v", up.Seen())
	}
}
