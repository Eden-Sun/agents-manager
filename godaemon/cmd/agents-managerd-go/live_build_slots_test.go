//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLiveBuildSlotsAreLeasedWithoutRust(t *testing.T) {
	c, h := liveL2Core(t, &liveL2Herdr{})
	code, body := liveL2Form(t, h, "/build-slots/acquire", url.Values{"holder": {"lead:1"}, "purpose": {"cargo check"}})
	var slot struct {
		Granted bool   `json:"granted"`
		Token   string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &slot); code != 200 || err != nil || !slot.Granted || slot.Token == "" {
		t.Fatalf("acquire: %d %s", code, body)
	}
	if n := liveL2Count(t, c.conn, "SELECT count(*) FROM build_slots WHERE holder='lead:1' AND bot_id='b1' AND status='held'"); n != 1 {
		t.Errorf("%d leases in the live database", n)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/build-slots", nil)
	req.Host, req.RemoteAddr = "127.0.0.1:45678", "127.0.0.1:43210"
	req.Header.Set("X-AM-Token", "fake-ui")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"active":1`) {
		t.Errorf("status: %d %s", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		path string
		form url.Values
		code int
		want string
	}{
		{"/build-slots/renew", url.Values{"holder": {"lead:1"}, "token": {slot.Token}}, 200, `"renewed":true`},
		{"/build-slots/renew", url.Values{"holder": {"lead:1"}}, 422, "missing field `token`"},
		{"/build-slots/release", url.Values{"holder": {"lead:1"}, "token": {slot.Token}}, 200, `"released":true`},
	} {
		if code, body := liveL2Form(t, h, tc.path, tc.form); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s", tc.path, code, body)
		}
	}
	if n := liveL2Count(t, c.conn, "SELECT count(*) FROM build_slots"); n != 0 {
		t.Errorf("%d leases left after release", n)
	}
}
