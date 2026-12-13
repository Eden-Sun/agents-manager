package agy

import (
	"os"
	"testing"
)

func TestL32EmbeddedAgyPythonHelpersAreByteIdenticalToTheGoldenCopies(t *testing.T) {
	for name, got := range map[string]string{"testdata/enrich.py": remoteEnrichPy, "testdata/persona_reply.py": remotePersonaReplyPy} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != got {
			t.Errorf("the embedded %s drifted from %s (embedded %d bytes, golden %d bytes)", name, name, len(got), len(raw))
		}
	}
}
