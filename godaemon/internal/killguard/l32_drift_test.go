package killguard

import (
	"os"
	"testing"
)

func TestL32EmbeddedKillGuardIsByteIdenticalToTheRustCopy(t *testing.T) {
	rust, err := os.ReadFile("testdata/kill_guard.sh")
	if err != nil {
		t.Fatal(err)
	}
	if remoteTemplate != string(rust) {
		t.Fatalf("the embedded kill_guard.sh drifted from testdata/kill_guard.sh (embedded %d bytes, Rust %d bytes)", len(remoteTemplate), len(rust))
	}
}
