package poller

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestOnlyAnAdoptedRunOfAHooklessBotIsHookless(t *testing.T) {
	cases := []struct {
		adopted, hooks int64
		want           bool
	}{{1, 0, true}, {1, 1, false}, {0, 0, false}, {0, 1, false}}
	for _, c := range cases {
		if got := IsHookless(&db.Bot{InjectHooks: c.hooks}, &db.Run{Adopted: c.adopted}); got != c.want {
			t.Fatalf("adopted=%d hooks=%d: got %v", c.adopted, c.hooks, got)
		}
	}
}

func TestAReplyOverTheCapKeepsItsHeadAndSaysSo(t *testing.T) {
	out := TruncateHooklessReply(strings.Repeat("甲", HooklessReplyMax+500))
	if !strings.HasPrefix(out, "甲") {
		t.Fatal("head lost")
	}
	if n := strings.Count(out, "甲"); n != HooklessReplyMax {
		t.Fatalf("kept %d", n)
	}
	if !strings.HasSuffix(out, "（終端擷取到此截斷）") {
		t.Fatal("no truncation note")
	}
}

func TestAReplyAtTheCapIsKeptWhole(t *testing.T) {
	in := strings.Repeat("甲", HooklessReplyMax-1) + " "
	if TruncateHooklessReply(in) != in {
		t.Fatal("a reply at the cap was changed")
	}
}

func TestTheCutDropsTrailingWhitespaceBeforeTheNote(t *testing.T) {
	in := strings.Repeat("甲", HooklessReplyMax-3) + " \n　" + "乙乙"
	if out := TruncateHooklessReply(in); out != strings.Repeat("甲", HooklessReplyMax-3)+"\n（終端擷取到此截斷）" {
		t.Fatalf("got tail %q", out[len(out)-40:])
	}
}
