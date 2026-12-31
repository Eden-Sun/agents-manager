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
	if toast := onlyEvent(t, events, "toast"); toast["kind"] != "alert" || toast["count"] != float64(1) || len(toast) != 4 {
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

func slideEventsAfter(t *testing.T, events chan string, wait time.Duration) []map[string]any {
	t.Helper()
	var got []map[string]any
	for _, raw := range drainSlideEvents(events, wait) {
		var ev map[string]any
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		got = append(got, ev)
	}
	return got
}

func evalOK(t *testing.T, s *session, js string) {
	t.Helper()
	var ignored any
	if err := s.eval(js+"; true", &ignored); err != nil {
		t.Fatal(err)
	}
}

func TestSlidesStopStatsFailureStaysHidden(t *testing.T) {
	for name, fail := range map[string]string{"rejects": "return Promise.reject(new Error('x'))", "throws": "throw new Error('x')"} {
		t.Run(name, func(t *testing.T) {
			_, s, events := joinedSlidesCapture(t)
			shareBlue(t, s)
			evalOK(t, s, "window.__unhandled = 0; window.__statCalls = 0; addEventListener('unhandledrejection', () => window.__unhandled++); RTCRtpSender.prototype.getStats = () => { window.__statCalls++; "+fail+" }")
			evalOK(t, s, "__makeClone(); __cloneTrack.stop()")
			got := slideEventsAfter(t, events, time.Second)
			onlyEvent(t, got, "clone_stopped")
			if n := evalCount(t, s, "window.__statCalls"); n != 0 {
				t.Fatalf("an unused clone must not be read: %d", n)
			}
			evalOK(t, s, "__shareTrack.stop()")
			got = append(got, slideEventsAfter(t, events, 1500*time.Millisecond)...)
			if final := onlyEvent(t, got, "stop_final"); final["result"] != "error" {
				t.Fatalf("stop_final: %v", final)
			}
			if n := evalCount(t, s, "window.__unhandled"); n != 0 {
				t.Fatalf("unhandled rejections seen by the page: %d", n)
			}
			for _, ev := range got {
				if ev["code"] == "page_error" {
					t.Fatalf("false page_error: %v", got)
				}
			}
		})
	}
}

func TestSlidesStopDiagnosticsWaitForTheRealStop(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	evalOK(t, s, "__makeClone(); __shareTrack.stop(); __shareSender.replaceTrack(__cloneTrack)")
	got := slideEventsAfter(t, events, 1500*time.Millisecond)
	onlyEvent(t, got, "clone_stopped")
	for _, ev := range got {
		if ev["code"] == "stop_info" || ev["code"] == "stop_final" {
			t.Fatalf("a taken-over stop must not be described: %v", got)
		}
	}
	before := time.Now()
	evalOK(t, s, "__cloneTrack.stop()")
	later := slideEventsAfter(t, events, 1500*time.Millisecond)
	info := onlyEvent(t, later, "stop_info")
	onlyEvent(t, later, "stop_final")
	if ms, _ := info["attachStopMs"].(float64); ms < 1400 || before.IsZero() {
		t.Fatalf("sample must be from the later stop: %v", info)
	}
}

func TestSlidesStopConfirmedLaterKeepsItsMoment(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	evalOK(t, s, "__makeClone(); window.__stoppedSignaling = pc.signalingState; __shareTrack.stop(); __shareSender.replaceTrack(null)")
	got := slideEventsAfter(t, events, 1500*time.Millisecond)
	onlyEvent(t, got, "stopped_by_page")
	if info := onlyEvent(t, got, "stop_info"); info["senders"] != float64(1) {
		t.Fatalf("sample must be from the moment of the stop: %v", info)
	}
	onlyEvent(t, got, "stop_final")
}

func TestSlidesStopBeforeAttachIsSeenIsUnknown(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	evalOK(t, s, "window.__autoStopMs = -1")
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	slideShare(t, s, slideShareLabel)
	info := onlyEvent(t, slideEventsAfter(t, events, 2*time.Second), "stop_info")
	if info["grantAttachMs"] != float64(-1) || info["attachStopMs"] != float64(-1) {
		t.Fatalf("unseen attach must be unknown: %v", info)
	}
}

func TestSlidesCustomStackFormatterIsNotUsed(t *testing.T) {
	_, events := autoStopped(t, "Error.prepareStackTrace = () => '    at x (https://a/b.js:9:9)\\n    at y (https://a/c.js:7:7)'")
	if info := onlyEvent(t, events, "stop_info"); info["stopAt"] != "" {
		t.Fatalf("stopAt with a custom formatter: %v", info)
	}
	onlyEvent(t, events, "stopped_by_page")
}
