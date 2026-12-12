package c7

import "testing"

func TestX12ScheduleHistoryAndPanesQueriesMatchRust(t *testing.T) {
	h := chain(t, openSeeded(t, ""))
	cases := []struct {
		path string
		code int
		body string
	}{
		{"/api/schedules/sch1/history?limit=1&limit=2", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`limit`" + `"}`},
		{"/api/schedules/sch1/history?limit=", 400, `{"error":"bad_request","message":"Failed to deserialize query string: limit: cannot parse integer from empty string"}`},
		{"/api/schedules/sch1/history?limit=99999999999999999999", 400, `{"error":"bad_request","message":"Failed to deserialize query string: limit: number too large to fit in target type"}`},
		{"/api/schedules/nope/history?limit=1&limit=2", 400, `{"error":"bad_request","message":"Failed to deserialize query string: duplicate field ` + "`limit`" + `"}`},
	}
	for _, c := range cases {
		rec := do(h, c.path, asUser())
		if rec.Code != c.code || rec.Body.String() != c.body {
			t.Errorf("%s: got %d %s, want %d %s", c.path, rec.Code, rec.Body.String(), c.code, c.body)
		}
	}
	if rec := do(h, "/api/schedules/sch1/history?limit=1&foo=a&foo=b", asUser()); rec.Code != 200 {
		t.Errorf("an unknown duplicated key must be ignored, got %d %s", rec.Code, rec.Body.String())
	}
	unowned := decode(t, do(h, "/api/panes?unowned=0&unowned=1", asUser()))["panes"].([]any)
	if len(unowned) != 1 || unowned[0].(map[string]any)["pane_id"] != "w2:p1" {
		t.Errorf("unowned=0&unowned=1 keeps the last value, got %d panes", len(unowned))
	}
	all := decode(t, do(h, "/api/panes?unowned=1&unowned=0", asUser()))["panes"].([]any)
	if len(all) != 2 {
		t.Errorf("unowned=1&unowned=0 keeps the last value, got %d panes", len(all))
	}
}
