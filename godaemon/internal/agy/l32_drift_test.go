package agy

import (
	"os"
	"regexp"
	"testing"
)

var l32RustConst = func(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?s)pub const ` + name + `: &str = r#"(.*?)"#;`)
}

func TestL32EmbeddedAgyPythonHelpersAreByteIdenticalToTheRustConstants(t *testing.T) {
	raw, err := os.ReadFile("../../../crates/am-base/src/agy_remote.rs")
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"ENRICH_PY": remoteEnrichPy, "PERSONA_REPLY_PY": remotePersonaReplyPy} {
		m := l32RustConst(name).FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s not found in crates/am-base/src/agy_remote.rs", name)
		}
		if string(m[1]) != got {
			t.Errorf("the embedded %s drifted from crates/am-base/src/agy_remote.rs (embedded %d bytes, Rust %d bytes)", name, len(got), len(m[1]))
		}
	}
}
