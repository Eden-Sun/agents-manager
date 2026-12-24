package tools

import "testing"

func TestAFileThatHoldsTheReplacementCharacterIsReadAndBrokenUTF8IsNot(t *testing.T) {
	r, err := parseReadReply("AM_FILE 4\na\ufffd")
	if err != nil || r.kind != readFile || r.text != "a\ufffd" {
		t.Fatalf("a valid file with U+FFFD: %+v, %v", r, err)
	}
	for _, bad := range []string{"AM_FILE 4\na\xf0\x90\x80", "AM_FILE 2\na\xff"} {
		if _, err := parseReadReply(bad); err == nil {
			t.Fatalf("parseReadReply(%q) must fail", bad)
		}
	}
}
