package msgtranslate

import (
	"strings"
	"testing"
)

func TestCleanReply(t *testing.T) {
	for in, want := range map[string]string{
		" <source>\n你好\n</source> ": "你好",
		"前言<source>中</source>後":     "中",
		"</source>abc<source>":      "abc",
	} {
		if got := CleanReply(in); got != want {
			t.Fatalf("%q -> %q", in, got)
		}
	}
}

func TestBuildRetryRequest(t *testing.T) {
	r := BuildRetryRequest("hi", "japanese_output")
	if !strings.HasPrefix(r.Prompt, retryJapanese+"\n") || !strings.Contains(r.Prompt, "<source>\nhi\n</source>") || r.MaxTokens != 8000 {
		t.Fatal(r.Prompt)
	}
}

func TestProseStats(t *testing.T) {
	if l, c := ProseStats("abc `code` 中文 ```\nxyz\n```"); l != 3 || c != 2 {
		t.Fatal(l, c)
	}
}
