package setup

import (
	"os"
	"testing"
)

func TestLocalGrokDispatcherMatchesTheRustDispatcherByteForByte(t *testing.T) {
	const exe, data = "/opt/am/agents-managerd", "/var/lib/am"
	for _, tc := range []struct{ name, instance string }{{"none", ""}, {"pilot", "pilot"}} {
		want, err := os.ReadFile("testdata/rust/grok_dispatch_" + tc.name + ".sh")
		if err != nil {
			t.Fatal(err)
		}
		if got := LocalGrokDispatchSH(exe, data, tc.instance); got != string(want) {
			t.Fatalf("%s: grok dispatcher differs from the Rust rendering:\n%s", tc.name, got)
		}
	}
}
