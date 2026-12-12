package ghauth

import (
	"strings"
	"testing"
)

func TestRedactSecretsMasksEveryGitHubTokenPrefixAndKeepsTheRest(t *testing.T) {
	cases := map[string]string{
		"boom gho_abcDEF123 and ghp_zzz and github_pat_11AAAA extra": "boom gho_*** and ghp_*** and github_pat_*** extra",
		"ghu_a ghs_b ghr_c": "ghu_*** ghs_*** ghr_***",
		"error: ghp_":       "error: ghp_***",
		"ghp":               "ghp",
	}
	for in, want := range cases {
		if got := RedactSecrets(in); got != want {
			t.Errorf("RedactSecrets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactCopiesEachInputByteOnceAtBothSizes(t *testing.T) {
	for _, n := range []int{4096, 8192} {
		input := strings.Repeat("stderr line without secrets\n", n/28+1)
		var copied int
		var copies int
		out := redactCounting(input, func(k int) {
			copies++
			copied += k
		})
		if out != input {
			t.Fatalf("output changed for a secret-free %d-byte input", len(input))
		}
		if copied != len(input) {
			t.Fatalf("copied %d bytes for %d-byte input (copies=%d), want each byte copied once", copied, len(input), copies)
		}
	}
}

func TestRedactKeepsMultibyteCharactersWhole(t *testing.T) {
	if got := RedactSecrets("日本語 ghp_abc中文 gho_x 結尾"); got != "日本語 ghp_***中文 gho_*** 結尾" {
		t.Fatalf("got %q", got)
	}
}
