package stop

import (
	"os"
	"strings"
	"testing"
)

const rustS6LSrc = "../../../../daemon/src/runners/s6_l.rs"

func TestFailInFlightSQLMatchesRustVerbatim(t *testing.T) {
	raw, err := os.ReadFile(rustS6LSrc)
	if err != nil {
		t.Fatalf("read %s: %v", rustS6LSrc, err)
	}
	src := string(raw)
	if n := strings.Count(src, `"`+inFlightOfRunSQL+`"`); n != 2 {
		t.Fatalf("fail_in_flight／fail_in_flight_or_owe SQL drifted from %s: found %d verbatim copies, want 2\n%s", rustS6LSrc, n, inFlightOfRunSQL)
	}
	q := strings.Index(src, "impl s6_ports::QueueServices for App")
	if q < 0 {
		t.Fatalf("%s no longer implements QueueServices", rustS6LSrc)
	}
	queue := src[q:]
	for _, fn := range []string{"async fn fail_in_flight(&self, run_id: &str, note: &str)", "async fn fail_in_flight_or_owe(&self, run_id: &str, note: &str)"} {
		i := strings.Index(queue, fn)
		if i < 0 {
			t.Fatalf("%s no longer defines %q", rustS6LSrc, fn)
		}
		if !strings.Contains(queue[i:min(len(queue), i+600)], inFlightOfRunSQL) {
			t.Errorf("%q no longer reads the in-flight turn with the guarded SQL", fn)
		}
	}
}
