package health

import (
	"encoding/json"
	"strings"
	"testing"
)

func responderSeverityOf(t *testing.T, responder map[string]any) string {
	t.Helper()
	out := BuildSnapshot(SnapshotInput{
		DaemonConnected: true,
		Supervisor:      map[string]any{"status": "idle", "responder": responder},
		System:          map[string]any{"status": "healthy"},
	})
	rh, ok := out["responder_health"].(map[string]any)
	if !ok {
		t.Fatalf("responder_health = %T", out["responder_health"])
	}
	return rh["status"].(string)
}

func TestWakePendingCountReadsEveryNumericShapeStatusJSONCanCarry(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want int64
	}{
		{"float64 from plain decode", float64(2), 2},
		{"int64 from status_json column", int64(2), 2},
		{"int", 2, 2},
		{"json.Number integer", json.Number("2"), 2},
		{"json.Number integral float form", json.Number("2.0"), 2},
		{"json.Number garbage", json.Number("x"), 0},
		{"absent", nil, 0},
		{"string is not a count", "2", 0},
	}
	for _, c := range cases {
		if got := wakePendingCount(c.v); got != c.want {
			t.Errorf("%s: wakePendingCount = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestAStoppedResponderWithRequestsWaitingIsDegradedWhateverNumberShapeArrives(t *testing.T) {
	for _, v := range []any{float64(2), int64(2), int(2), json.Number("2")} {
		got := responderSeverityOf(t, map[string]any{"status": "stopped", "wake_pending": v})
		if got != "degraded" {
			t.Errorf("wake_pending %T(%v): responder severity = %s, want degraded", v, v, got)
		}
	}
}

func TestAStoppedResponderWithNobodyWaitingStaysHealthyUnderEveryNumberShape(t *testing.T) {
	for _, v := range []any{float64(0), int64(0), int(0), json.Number("0"), nil} {
		got := responderSeverityOf(t, map[string]any{"status": "stopped", "wake_pending": v})
		if got != "healthy" {
			t.Errorf("wake_pending %T(%v): responder severity = %s, want healthy", v, v, got)
		}
	}
}

func TestAResponderStatusJSONDecodedWithUseNumberIsNotReadAsZeroWaiting(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"status":"stopped","wake_pending":2}`))
	dec.UseNumber()
	var responder map[string]any
	if err := dec.Decode(&responder); err != nil {
		t.Fatal(err)
	}
	if got := responderSeverityOf(t, responder); got != "degraded" {
		t.Fatalf("responder severity = %s, want degraded", got)
	}
}
