package agy

import (
	"os"
	"testing"
)

func TestDispatchScriptMatchesTheRustDispatcherByteForByte(t *testing.T) {
	const exe, data = "/opt/am/agents-managerd", "/var/lib/am"
	for _, tc := range []struct{ name, instance string }{{"none", ""}, {"pilot", "pilot"}} {
		want, err := os.ReadFile("testdata/rust/agy_dispatch_" + tc.name + ".sh")
		if err != nil {
			t.Fatal(err)
		}
		if got := DispatchScript(exe, data, tc.instance); got != string(want) {
			t.Fatalf("%s: agy dispatcher differs from the Rust rendering", tc.name)
		}
	}
}
