package hookproc

import "testing"

func TestL46OnlyAnAuthenticationStopReportsAgyLogout(t *testing.T) {
	for detail, want := range map[string]int{
		"401 UNAUTHENTICATED: invalid credentials": 1,
		"429 RESOURCE_EXHAUSTED":                   0,
		"500 internal":                             0,
		"network error: connection reset":          0,
		"request timeout":                          0,
	} {
		t.Run(detail, func(t *testing.T) {
			e := setup(t)
			e.agyTurn("t1", "say OK")
			e.agyProcess(agyStopPayload(map[string]any{"terminationReason": "ERROR", "error": detail}))
			if e.status("t1") != "failed" || e.count("auth g") != want {
				t.Fatalf("status=%s calls=%v", e.status("t1"), e.log.all())
			}
		})
	}
}
