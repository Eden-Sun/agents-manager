package baseline

import (
	"os"
	"strings"
	"testing"
)

const rustHostBaseline = "../../../../crates/am-base/src/host_baseline.rs"

func rustProbeLiteral(t *testing.T, name string) string {
	t.Helper()
	src, err := os.ReadFile(rustHostBaseline)
	if err != nil {
		t.Fatal(err)
	}
	head := "const " + name + ": &str = r#\""
	i := strings.Index(string(src), head)
	if i < 0 {
		t.Fatalf("no Rust literal %s", name)
	}
	rest := string(src)[i+len(head):]
	j := strings.Index(rest, "\"#;")
	if j < 0 {
		t.Fatalf("unterminated Rust literal %s", name)
	}
	return rest[:j]
}

func TestProbeTemplateIsTheRustBaselineShByteForByte(t *testing.T) {
	t.Parallel()
	if want := rustProbeLiteral(t, "BASELINE_SH_TEMPLATE"); baselineSHTemplate != want {
		t.Fatalf("baseline probe template differs from the Rust BASELINE_SH_TEMPLATE (got %d bytes, want %d)", len(baselineSHTemplate), len(want))
	}
}

func TestProbeTemplateIsTheRustAgyRtkProbeByteForByte(t *testing.T) {
	t.Parallel()
	if want := rustProbeLiteral(t, "AGY_RTK_PROBE_SH"); agyRTKProbeSH != want {
		t.Fatalf("agy-rtk probe differs from the Rust AGY_RTK_PROBE_SH (got %d bytes, want %d)", len(agyRTKProbeSH), len(want))
	}
}
