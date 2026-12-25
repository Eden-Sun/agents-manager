package schedules

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestScheduleHolidaysRouteIsUserOnly(t *testing.T) {
	configureHandlers(t)
	w := send(http.MethodGet, "/api/schedules/holidays", "", "X-AM-Token", handlerToken)
	if w.Code != http.StatusOK {
		t.Fatalf("user GET holidays = %d %s", w.Code, w.Body)
	}
	var body struct {
		CoveredUntil string `json:"covered_until"`
		Days         []struct {
			Date string `json:"date"`
			Name string `json:"name"`
		} `json:"days"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.CoveredUntil != "2027-12-31" {
		t.Fatalf("covered_until = %q", body.CoveredUntil)
	}
	if len(body.Days) != 46 {
		t.Fatalf("want 46 days, got %d", len(body.Days))
	}
	if body.Days[0].Date != "2026-01-01" || body.Days[21].Date != "2026-12-25" || body.Days[21].Name != "行憲紀念日" || body.Days[45].Date != "2027-12-31" {
		t.Fatalf("unexpected days: %+v %+v %+v", body.Days[0], body.Days[21], body.Days[45])
	}
	for i := 1; i < len(body.Days); i++ {
		if body.Days[i-1].Date >= body.Days[i].Date {
			t.Fatalf("days not sorted at %d", i)
		}
	}
	w = send(http.MethodGet, "/api/schedules/holidays", "", "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "bot-token")
	if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("bot GET holidays = %d %s, want 401/403", w.Code, w.Body)
	}
}
