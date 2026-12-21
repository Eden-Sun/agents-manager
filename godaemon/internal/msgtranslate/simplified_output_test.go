package msgtranslate

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
)

func TestSimplifiedReplyIsReturnedAndCachedAsTraditionalAndFlagged(t *testing.T) {
	r := newRig(t, localZHSimp)
	r.seedMessage("m1", "assistant", "hello there")
	out, err := r.Translate(bg, "m1", "hello there")
	if err != nil || out["translation"] != zhconvert.ToTraditional(localZHSimp) || zhconvert.IsMostlySimplified(out["translation"].(string)) || r.api.n() != 1 {
		t.Fatal(out, err, r.api.n())
	}
	e, ok := r.load(bg, r.path("m1", "hello there"))
	if !ok || e.Translation != out["translation"] || e.AttemptLog[0].Checks.(map[string]any)["simplified_output"] != true {
		t.Fatal(e)
	}
}

func TestTraditionalReplyIsUnchangedAndNotFlagged(t *testing.T) {
	reply := localZHTrad + " 記憶體、資料庫、軟體，見 `这个问题` 與 https://example.com/a 。"
	markdown := "## 標題\n\n" + reply + "\n\n| a | b |\n| - | - |\n| 1 | 2 |\n\n```\n这个问题\n```\nThe parser was fixed."
	if got := zhconvert.ToTraditional(markdown); got != markdown {
		t.Fatal(got)
	}
	r := newRig(t, reply)
	r.seedMessage("m1", "assistant", "hello there")
	out, err := r.Translate(bg, "m1", "hello there")
	if err != nil || out["translation"] != reply {
		t.Fatal(out, err)
	}
	if _, has := localCheckFlags("hello there", reply)["simplified_output"]; has {
		t.Fatal("繁體不標記")
	}
}

func TestCachedSimplifiedEntryIsServedTraditionalWithoutRewritingTheFile(t *testing.T) {
	r := newRig(t)
	r.seedMessage("m1", "assistant", "hello there")
	path := r.path("m1", "hello there")
	if err := r.save(bg, path, CacheEntry{Translation: localZHSimp, Model: "m", PromptVersion: promptVersion}); err != nil {
		t.Fatal(err)
	}
	out, err := r.Translate(bg, "m1", "hello there")
	if err != nil || out["cached"] != true || out["translation"] != zhconvert.ToTraditional(localZHSimp) || r.api.n() != 0 {
		t.Fatal(out, err)
	}
	if e, ok := r.load(bg, path); !ok || e.Translation != localZHSimp {
		t.Fatal(e)
	}
}
