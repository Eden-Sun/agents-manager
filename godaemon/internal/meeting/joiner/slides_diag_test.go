package joiner

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"
)

func autoStopped(t *testing.T, setup string) (*session, []map[string]any) {
	t.Helper()
	_, s, events := joinedSlidesCapture(t)
	var ignored any
	if err := s.eval(setup+"; window.__autoStopMs = 130; true", &ignored); err != nil {
		t.Fatal(err)
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: reason=%q", reason)
	}
	waitFor(t, 15*time.Second, "page stop", func() bool {
		var st string
		return s.eval("window.__shareTrack ? window.__shareTrack.readyState : ''", &st) == nil && st == "ended"
	})
	var got []map[string]any
	for _, raw := range drainSlideEvents(events, 2500*time.Millisecond) {
		var ev map[string]any
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		got = append(got, ev)
	}
	return s, got
}

func onlyEvent(t *testing.T, events []map[string]any, code string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, ev := range events {
		if ev["code"] == code {
			found = append(found, ev)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one %s event, got %d: %v", code, len(found), events)
	}
	return found[0]
}

func TestSlidesPageStopIsDescribed(t *testing.T) {
	_, events := autoStopped(t, "window.__toast = 'alert'")
	info := onlyEvent(t, events, "stop_info")
	at, _ := info["stopAt"].(string)
	if len(at) > 80 || !regexp.MustCompile(`^\d+:\d+(,\d+:\d+){1,3}$`).MatchString(at) {
		t.Fatalf("stopAt: %q", at)
	}
	if info["signaling"] == "other" || info["connection"] == "other" || info["senders"] != float64(1) {
		t.Fatalf("connection sample: %v", info)
	}
	if ms, _ := info["attachStopMs"].(float64); ms < 50 || ms > 2000 {
		t.Fatalf("attachStopMs: %v", info)
	}
	final := onlyEvent(t, events, "stop_final")
	if result, _ := final["result"].(string); result == "" {
		t.Fatalf("stop_final: %v", final)
	}
	if toast := onlyEvent(t, events, "toast"); toast["kind"] != "alert" || toast["count"] != float64(1) || len(toast) != 3 {
		t.Fatalf("toast: %v", toast)
	}
}

func TestSlidesStopSurvivesBrokenDiagnostics(t *testing.T) {
	_, events := autoStopped(t, "Error.stackTraceLimit = 0; RTCRtpSender.prototype.getStats = () => { throw new Error('x') }; RTCPeerConnection.prototype.getSenders = (orig => function () { if (window.__shareTrack && window.__breakSenders) throw new Error('x'); return orig.call(this) })(RTCPeerConnection.prototype.getSenders)")
	if info := onlyEvent(t, events, "stop_info"); info["stopAt"] != "" {
		t.Fatalf("stopAt without a stack: %v", info)
	}
	if final := onlyEvent(t, events, "stop_final"); final["frames"] != float64(-1) || (final["result"] != "error" && final["result"] != "gone") {
		t.Fatalf("stop_final: %v", final)
	}
	onlyEvent(t, events, "stopped_by_page")
}
