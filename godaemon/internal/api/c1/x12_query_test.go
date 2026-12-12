package c1

import (
	"net/http"
	"testing"
)

func TestX12QueryDuplicatesAndBadIntegersMatchRust(t *testing.T) {
	_, _, h := serve(t, "")
	user := map[string]string{"X-AM-Token": uiTok}
	cases := []struct {
		path string
		code int
		body string
	}{
		{"/api/translate-records?limit=1&limit=2", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`limit`" + `"}`},
		{"/api/translate-records?project_id=p1&project_id=p2", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`project_id`" + `"}`},
		{"/api/translate-records?limit=", 400, `{"error":"bad_request","message":"Failed to deserialize query string: limit: cannot parse integer from empty string"}`},
		{"/api/translate-records?limit=99999999999999999999999", 400, `{"error":"bad_request","message":"Failed to deserialize query string: limit: number too large to fit in target type"}`},
		{"/api/release-triage?kind=claude&kind=codex", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`kind`" + `"}`},
		{"/api/release-triage?version=1&version=2", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`version`" + `"}`},
	}
	for _, c := range cases {
		rec := get(h, c.path, user)
		if rec.Code != c.code || rec.Body.String() != c.body {
			t.Errorf("%s: got %d %s, want %d %s", c.path, rec.Code, rec.Body.String(), c.code, c.body)
		}
	}
	if rec := get(h, "/api/translate-records?zzz=1&zzz=2", user); rec.Code != http.StatusOK {
		t.Errorf("an unknown duplicated key must be ignored, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(h, "/api/release-triage?zzz=1&zzz=2", user); rec.Code != http.StatusOK {
		t.Errorf("an unknown duplicated key must be ignored on release-triage, got %d %s", rec.Code, rec.Body.String())
	}
}
