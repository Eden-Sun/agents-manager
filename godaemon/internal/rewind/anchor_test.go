package rewind

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	anchorSID    = "66c4bdfb-5480-4180-a8ff-cb7c591a4e4e"
	anchorBefore = "22bbc7ad-b205-4719-b121-42f6a4def0dd"
)

func anchorReal(t *testing.T) string {
	t.Helper()
	return fx(t, "claude_2.1.289_rewind_then_exit.jsonl")
}

func leafOf(s *string) string {
	if s == nil {
		return "<root>"
	}
	return *s
}

func TestAnchorTheRealRewindLeavesNothingInTheTranscript(t *testing.T) {
	real := anchorReal(t)
	var last string
	for _, l := range strings.Split(real, "\n") {
		if strings.Contains(l, `"last-prompt"`) {
			last = l
		}
	}
	if !strings.Contains(last, "88a06305") || strings.Contains(last, "explicit") {
		t.Fatal(last)
	}
}

func TestAnchorTheRewoundPromptIsFoundAndItsParentIsTheRewindPoint(t *testing.T) {
	real := anchorReal(t)
	if leaf, ok := AnchorFind(real, "Say only: BRAVO", 0); !ok || leafOf(leaf) != anchorBefore {
		t.Fatalf("BRAVO: %v %v", leafOf(leaf), ok)
	}
	if leaf, ok := AnchorFind(real, "  Say  only:  BRAVO\n", 0); !ok || leafOf(leaf) != anchorBefore {
		t.Fatalf("whitespace is not a difference: %v %v", leafOf(leaf), ok)
	}
	if leaf, ok := AnchorFind(real, "Say only: ALPHA", 0); !ok || leaf != nil {
		t.Fatalf("first prompt should pin the empty conversation: %v %v", leafOf(leaf), ok)
	}
	if _, ok := AnchorFind(real, "Say only: DELTA", 0); ok {
		t.Fatal("not in the transcript")
	}
	if _, ok := AnchorFind(real, "Say only: BRAVO", 1); ok {
		t.Fatal("no older identical prompt")
	}
}

func TestAnchorAPromptWhoseFirstLineMatchesButTheRestDoesNotIsNotGuessed(t *testing.T) {
	if _, ok := AnchorFind(anchorReal(t), "Say only: BRAVO\nand more", 0); ok {
		t.Fatal("guessed")
	}
}

func TestAnchorTheSameWordsTwiceSkipTheNewerOneLikeTheMenu(t *testing.T) {
	j := `{"type":"user","uuid":"u1","parentUuid":null,"message":{"role":"user","content":"again"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}
{"type":"user","uuid":"u2","parentUuid":"a1","message":{"role":"user","content":"again"}}
{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}
`
	if leaf, ok := AnchorFind(j, "again", 0); !ok || leafOf(leaf) != "a1" {
		t.Fatalf("skip 0: %v %v", leafOf(leaf), ok)
	}
	if leaf, ok := AnchorFind(j, "again", 1); !ok || leaf != nil {
		t.Fatalf("skip 1: %v %v", leafOf(leaf), ok)
	}
}

func TestAnchorOnlyTheLiveBranchIsWalked(t *testing.T) {
	real := anchorReal(t)
	before := anchorBefore
	delta := `{"type":"user","uuid":"d1","parentUuid":"22bbc7ad-b205-4719-b121-42f6a4def0dd","message":{"role":"user","content":"Say only: DELTA"}}`
	j := real + AnchorLine(anchorSID, &before) + "\n" + delta + "\n"
	if _, ok := AnchorFind(j, "Say only: CHARLIE", 0); ok {
		t.Fatal("old branch must not be found")
	}
	if leaf, ok := AnchorFind(j, "Say only: DELTA", 0); !ok || leafOf(leaf) != anchorBefore {
		t.Fatalf("new branch: %v %v", leafOf(leaf), ok)
	}
	onlyAnchor := real + AnchorLine(anchorSID, &before) + "\n"
	if _, ok := AnchorFind(onlyAnchor, "Say only: BRAVO", 0); ok {
		t.Fatal("already rewound away is not on the chain")
	}
	if leaf, ok := AnchorFind(onlyAnchor, "Say only: ALPHA", 0); !ok || leaf != nil {
		t.Fatalf("ALPHA: %v %v", leafOf(leaf), ok)
	}
}

func TestAnchorPastedAndToolRowsAreReadLikeTheCLIWroteThem(t *testing.T) {
	j := `{"type":"user","uuid":"u1","parentUuid":"p0","message":{"role":"user","content":"\n\n<pasted_content id=\"c4ab\">\nhello there friend\n</pasted_content id=\"c4ab\">\n"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"tool_use"}]}}
{"type":"user","uuid":"t1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","content":"hello there friend"}]}}
{"type":"user","uuid":"m1","parentUuid":"t1","isMeta":true,"message":{"role":"user","content":"hello there friend"}}
`
	if leaf, ok := AnchorFind(j, "hello there friend", 0); !ok || leafOf(leaf) != "p0" {
		t.Fatalf("tool_result and meta rows are not user messages: %v %v", leafOf(leaf), ok)
	}
}

func TestAnchorTheAnchorIsNeededUntilItIsWrittenOrANewTurnLands(t *testing.T) {
	leaf := anchorBefore
	exit := `{"type":"file-history-snapshot","messageId":"x"}
{"type":"cost-state"}
{"type":"last-prompt","leafUuid":"88a06305-846c-43c9-b185-00db02270335"}
`
	if got := AnchorNeed(exit, &leaf); got != NeedAppend {
		t.Fatalf("exit: %v", got)
	}
	written := exit + AnchorLine(anchorSID, &leaf) + "\n"
	if got := AnchorNeed(written, &leaf); got != NeedAlreadyThere {
		t.Fatalf("written: %v", got)
	}
	if got := AnchorNeed(written+`{"type":"cost-state"}`+"\n", &leaf); got != NeedAlreadyThere {
		t.Fatalf("resume then exit: %v", got)
	}
	overridden := written + `{"type":"last-prompt","leafUuid":"88a06305-846c-43c9-b185-00db02270335"}` + "\n"
	if got := AnchorNeed(overridden, &leaf); got != NeedAppend {
		t.Fatalf("overridden: %v", got)
	}
	newTurn := written + fmt.Sprintf(`{"type":"user","uuid":"d1","parentUuid":"%s","message":{"role":"user","content":"x"}}`, anchorBefore) + "\n"
	if got := AnchorNeed(newTurn, &leaf); got != NeedObsolete {
		t.Fatalf("new turn: %v", got)
	}
	sidechain := `{"type":"user","uuid":"s1","isSidechain":true,"message":{"role":"user","content":"x"}}`
	if got := AnchorNeed(sidechain, &leaf); got != NeedAppend {
		t.Fatalf("sidechain: %v", got)
	}
	empty := AnchorLine(anchorSID, nil) + "\n"
	if !strings.Contains(empty, `"leafUuid":null`) {
		t.Fatal(empty)
	}
	if got := AnchorNeed(empty, nil); got != NeedAlreadyThere {
		t.Fatalf("empty root: %v", got)
	}
	if got := AnchorNeed(empty, &leaf); got != NeedAppend {
		t.Fatalf("empty root vs leaf: %v", got)
	}
}

func TestAnchorApplyAppendsOnceAndRespectsAReplacedFile(t *testing.T) {
	real := anchorReal(t)
	dir := t.TempDir()
	p := filepath.Join(dir, anchorSID+".jsonl")
	if err := os.WriteFile(p, []byte(real), 0o600); err != nil {
		t.Fatal(err)
	}
	leaf := anchorBefore
	if got, err := AnchorApply(p, anchorSID, &leaf, uint64(len(real))); err != nil || got != NeedAppend {
		t.Fatalf("first: %v %v", got, err)
	}
	if got, err := AnchorApply(p, anchorSID, &leaf, uint64(len(real))); err != nil || got != NeedAlreadyThere {
		t.Fatalf("second: %v %v", got, err)
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(after), `"rewound":true`); n != 1 {
		t.Fatalf("rewound lines = %d", n)
	}
	if !strings.HasSuffix(string(after), AnchorLine(anchorSID, &leaf)+"\n") {
		t.Fatal("anchor should be the last line")
	}
	if got, err := AnchorApply(p, anchorSID, &leaf, uint64(len(after))+1); err != nil || got != NeedObsolete {
		t.Fatalf("shrunk file: %v %v", got, err)
	}
	q := filepath.Join(dir, "no-newline.jsonl")
	if err := os.WriteFile(q, []byte(`{"type":"cost-state"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnchorApply(q, anchorSID, &leaf, 0); err != nil {
		t.Fatal(err)
	}
	qb, _ := os.ReadFile(q)
	if n := len(strings.Split(strings.TrimRight(string(qb), "\n"), "\n")); n != 2 {
		t.Fatalf("lines = %d", n)
	}
}

func TestAnchorATurnLandingBetweenScanAndAppendMakesTheAnchorObsolete(t *testing.T) {
	real := anchorReal(t)
	dir := t.TempDir()
	p := filepath.Join(dir, anchorSID+".jsonl")
	if err := os.WriteFile(p, []byte(real), 0o600); err != nil {
		t.Fatal(err)
	}
	leaf := anchorBefore
	f, err := openAnchorFile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := anchorDecideAndAppend(f, p, anchorSID, &leaf, uint64(len(real)), func() {
		w, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		fmt.Fprintf(w, `{"type":"user","uuid":"n1","parentUuid":"%s","message":{"role":"user","content":"new turn"}}`+"\n", anchorBefore)
		fmt.Fprintf(w, `{"type":"assistant","uuid":"n2","parentUuid":"n1","message":{"role":"assistant","content":[{"type":"text","text":"OK"}]}}`+"\n")
	})
	if err != nil || got != NeedObsolete {
		t.Fatalf("got %v %v", got, err)
	}
	after, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimRight(string(after), "\n"), "\n")
	var lastPrompt string
	for _, l := range lines {
		if strings.Contains(l, `"last-prompt"`) {
			lastPrompt = l
		}
	}
	if strings.Contains(lastPrompt, `"rewound":true`) {
		t.Fatalf("the last last-prompt must not be the anchor: %s", lastPrompt)
	}
	if strings.Contains(string(after), `"rewound":true`) {
		t.Fatal("no anchor line may be written")
	}
}

func TestAnchorAReplacedTranscriptDoesNotReceiveTheAnchor(t *testing.T) {
	real := anchorReal(t)
	dir := t.TempDir()
	p := filepath.Join(dir, anchorSID+".jsonl")
	if err := os.WriteFile(p, []byte(real), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.jsonl")
	replacement := real + `{"type":"cost-state"}` + "\n"
	if err := os.WriteFile(other, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	leaf := anchorBefore
	f, err := openAnchorFile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := anchorDecideAndAppend(f, p, anchorSID, &leaf, uint64(len(real)), func() {
		if err := os.Rename(other, p); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil || got != NeedObsolete {
		t.Fatalf("got %v %v", got, err)
	}
	if after, _ := os.ReadFile(p); string(after) != replacement {
		t.Fatal("the replacement file must be unchanged")
	}
	if _, err := os.ReadFile(other); err == nil {
		t.Fatal("other should have moved")
	}
}
