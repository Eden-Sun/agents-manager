package hookrecv

import (
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pinScript(t *testing.T, name, got, wantHash string) {
	t.Helper()
	if h := fmt.Sprintf("%x", sha256.Sum256([]byte(got))); h != wantHash {
		t.Fatalf("%s sha256 = %s, want %s", name, h, wantHash)
	}
}

func TestSpoolScriptsPinned(t *testing.T) {
	t.Parallel()
	claim, err := ClaimScript("botX", ".config/agents-manager")
	if err != nil {
		t.Fatal(err)
	}
	ack, err := AckScript("botX", ".config/agents-manager")
	if err != nil {
		t.Fatal(err)
	}
	scan := ScanScript(".config/agents-manager")
	pinScript(t, "claim", claim, "8bdc30f62914bf330cffb70cb2959d835941f8d37e2ca50dc00d4047e5a2975e")
	pinScript(t, "ack", ack, "48d1388fc20e2ec697680ad2cc8e797c9acbd76d44c4ca64abb1f467a0b69b4b")
	pinScript(t, "scan", scan, "e8869d4bc3cd3380e9b9e0abbeb3be342c14819f26ad603602575b20c97c5ebe")
}

func TestSharedConstantsPinned(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]string{
		"RelayAnnounceEvent":      RelayAnnounceEvent,
		"SpawnClaimEvent":         SpawnClaimEvent,
		"ClaimCollisionEvent":     ClaimCollisionEvent,
		"policyReason":            policyReason,
		"AgyNotIdleReason":        AgyNotIdleReason,
		"killGuardUnavailableMsg": killGuardUnavailableMsg,
	} {
		want := map[string]string{
			"RelayAnnounceEvent":      "AmRelayAnnounce",
			"SpawnClaimEvent":         "AmSpawnClaim",
			"ClaimCollisionEvent":     "AmClaimCollisionCheck",
			"policyReason":            "PreToolUse hook failed. This hook is configured to block continuation on failure",
			"AgyNotIdleReason":        "agy stop with background work still running",
			"killGuardUnavailableMsg": "擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。",
		}[name]
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
