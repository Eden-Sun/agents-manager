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
	pinScript(t, "claim", claim, "34400b4d575063280aaf0cf3b9e86e58a01bdf68cb447a003a1fe9a95def492c")
	pinScript(t, "ack", ack, "b61086ea16ab09adc253ad39bc1a938a6b94a9c5a3dd3b1cec068712e2f3ca54")
	pinScript(t, "scan", scan, "e3654a9e3002eaebae35dab4ff25fd93a5688407d289dca7996ea60c27af4f59")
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
