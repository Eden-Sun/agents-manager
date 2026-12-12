package agy

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestL32RemoteDispatcherMatchesRustWithAndWithoutAnInstance(t *testing.T) {
	raw, err := os.ReadFile("../../../crates/am-base/src/agy_remote.rs")
	if err != nil {
		t.Fatal(err)
	}
	_, src, ok := strings.Cut(string(raw), "pub fn dispatch_sh(")
	if !ok {
		t.Fatal("missing dispatch_sh")
	}
	src, _, _ = strings.Cut(src, "\n}")
	literal := func(pattern string) string {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("missing Rust string %s", pattern)
		}
		s, err := strconv.Unquote(regexp.MustCompile(`\\\n[ \t]*`).ReplaceAllString(m[1], ""))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	python := func(name string) string {
		m := l32RustConst(name).FindSubmatch(raw)
		if m == nil {
			t.Fatal(name)
		}
		return string(m[1])
	}
	template := literal(`(?s)format!\(\s*("#!/bin/sh.*?"),\s*gate = gate,`)
	const fallback = "'{\"injectSteps\":[{\"systemMessage\":{\"systemMessage\":\"執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`Co-Authored-By: Gemini <noreply@google.com>`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。\"}}]}'"
	for instance, gate := range map[string]string{
		"":     literal(`None => (".*")\.to_string`),
		"demo": strings.NewReplacer("{{", "{", "}}", "}", "{}", "'demo'").Replace(literal(`Some\(slug\) => format!\((".*"), sh_quote`)),
	} {
		want := strings.NewReplacer("{{", "{", "}}", "}", "{root}", "root", "{gate}", gate, "{py}", python("ENRICH_PY"), "{reply_py}", python("PERSONA_REPLY_PY"), "{fallback_reply}", fallback).Replace(template)
		got := RemoteDispatchScript("root", instance)
		if got != want {
			i := 0
			for i < len(got) && i < len(want) && got[i] == want[i] {
				i++
			}
			t.Errorf("instance %q: first difference at byte %d, Go %q Rust %q", instance, i, got[i:min(i+45, len(got))], want[i:min(i+45, len(want))])
		}
	}
}
