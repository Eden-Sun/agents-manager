//go:build windows

package runwire

import (
	"strings"
	"testing"
)

func TestShimExportLineQuotesPowerShellApostrophes(t *testing.T) {
	line := shimExportLine(`'C:\Users\a b\Roaming ’測試\o'\''x\bin'`)
	for _, want := range []string{`'C:\Users\a b\Roaming ’’測試\o''x\bin;'`, "$env:Path"} {
		if !strings.Contains(line, want) {
			t.Fatalf("missing %q in %q", want, line)
		}
	}
	if strings.Contains(line, "export ") || !strings.HasSuffix(line, "\n") {
		t.Fatalf("not a PowerShell line: %q", line)
	}
}
