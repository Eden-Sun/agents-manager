package agyscreen

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const stepsRunning156 = `● Edited 1 file (a.rs)
  我先讀規格，再改解析器。
3/9 steps · 1 skipped
  ✓ Read the spec
  ✓ Write the parser
> 3. Run the tests
  4. [ ] Update docs
  ⋮ 1 earlier
  [ ] Write the changelog
  ⋮ 2 more
Running command... 18s
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high
`

const quoted156 = `  我看到畫面上寫著「Thinking... 12s」與「2/5 steps」，之後就結束了。
  這段是引文，不是進度。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                              Gemini 3.8 Flash · high
`

func TestStatusBlockCoversOnlyTheRunAboveTheComposer(t *testing.T) {
	lines := composer.Lines(stepsRunning156)
	top := -1
	for i, l := range lines {
		if isRule(l) {
			top = i
			break
		}
	}
	if top < 0 {
		t.Fatal("no composer rule in fixture")
	}
	if got, ok := StatusBlockStart(lines, top); !ok || got != 2 {
		t.Errorf("StatusBlockStart = %d, %v; want 2 (從 3/9 steps 起算到框線)", got, ok)
	}
	quotedLines := composer.Lines(quoted156)
	quotedTop := -1
	for i, l := range quotedLines {
		if isRule(l) {
			quotedTop = i
			break
		}
	}
	if _, ok := StatusBlockStart(quotedLines, quotedTop); ok {
		t.Error("quoted reply above the composer must not be a status block")
	}
	if !IsProgressLine("  Running command... 18s") {
		t.Error("Running command... 18s should be a progress line")
	}
	if !IsProgressLine("⋮ 2 more") {
		t.Error("⋮ 2 more should be a progress line")
	}
	if IsProgressLine("  我看到 Thinking... 12s") {
		t.Error("quoted timer inside prose should not be a progress line")
	}
}

func TestStatusBlockRangeIsTheRunAboveTheComposerTopRule(t *testing.T) {
	start, end, ok := StatusBlockRange(stepsRunning156)
	if !ok || start != 2 || end != 11 {
		t.Errorf("StatusBlockRange = %d..%d, %v; want 2..11, true", start, end, ok)
	}
	if _, _, ok := StatusBlockRange(quoted156); ok {
		t.Error("quoted reply must not produce a status block range")
	}
	if _, _, ok := StatusBlockRange("no composer here\n○ Running (x)\n"); ok {
		t.Error("a screen with fewer than two rules has no status block range")
	}
}
