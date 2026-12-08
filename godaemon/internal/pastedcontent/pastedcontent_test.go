package pastedcontent

import "testing"

func TestAWrappedAndEscapedPromptIsRecognisedAsWhatWeSent(t *testing.T) {
	wrapped := "\n\n<pasted_content id=\"0a9f\">\n跑測試\n</pasted_content id=\"0a9f\">\n"
	if got := Original(wrapped); got != "跑測試" {
		t.Fatalf("%q", got)
	}
	if !IsSent(wrapped, "跑測試\n") || !IsSent("same", "same") || IsSent("跑測試 ", "跑測試") {
		t.Fatal("wrapped text must match after trimming; unwrapped text only byte for byte")
	}
	if got := Original(`a <\pasted_content b <\/pasted_content`); got != "a <pasted_content b </pasted_content" {
		t.Fatalf("%q", got)
	}
	unclosed := "<pasted_content id=\"0a9f\">\nx"
	if Original(unclosed) != unclosed {
		t.Fatal("an unclosed block is left as it was")
	}
}
