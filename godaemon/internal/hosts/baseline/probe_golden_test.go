package baseline

import (
	"os"
	"path/filepath"
	"testing"
)

func probeLiteral(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProbeTemplateIsTheRustBaselineShByteForByte(t *testing.T) {
	t.Parallel()
	if want := probeLiteral(t, "BASELINE_SH_TEMPLATE"); baselineSHTemplate != want {
		t.Fatalf("baseline probe template differs from the Rust BASELINE_SH_TEMPLATE (got %d bytes, want %d)", len(baselineSHTemplate), len(want))
	}
}

func TestProbeTemplateIsTheRustAgyRtkProbeByteForByte(t *testing.T) {
	t.Parallel()
	if want := probeLiteral(t, "AGY_RTK_PROBE_SH"); agyRTKProbeSH != want {
		t.Fatalf("agy-rtk probe differs from the Rust AGY_RTK_PROBE_SH (got %d bytes, want %d)", len(agyRTKProbeSH), len(want))
	}
}
