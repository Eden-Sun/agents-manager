package screen

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const agyCtxRule = "──────────────────────────────────────────────────────────── ctx 42% ──────────"

func agy1530Screen(notice string) string {
	return agyHeader() +
		agyRule + "\n" +
		"> 請幫我重構資料庫模組\n" +
		"\n" +
		"● Read(db.rs) (ctrl+o to expand)\n" +
		"\n" +
		"  已成功重構 db.rs 模組，所有測試皆已通過。\n" +
		"\n" +
		notice +
		agyCtxRule + "\n" +
		">\n" +
		agyRule + "\n" +
		"? for shortcuts                                                                 Gemini 3.8 Flash · high\n"
}

func TestAgy1530CtxDividerAndOpenTimeNoticeKeepPromptAndReply(t *testing.T) {
	for _, notice := range []string{"", "⚠ Conversation already open in another window.\n\n", "Conversation already open\n\n", "  Conversation already open (another agy process holds it)\n"} {
		screen := agy1530Screen(notice)
		if echo, ok := LastPromptEchoText("agy", screen); !ok || echo != "請幫我重構資料庫模組" {
			t.Fatalf("%q: echo %q ok=%v", notice, echo, ok)
		}
		reply, ok := clean(t, "agy", screen)
		if !ok || !strings.Contains(reply, "已成功重構 db.rs 模組，所有測試皆已通過。") {
			t.Fatalf("%q: reply %q", notice, reply)
		}
		for _, bad := range []string{"ctx 42%", "? for shortcuts", "Conversation already open"} {
			if strings.Contains(reply, bad) {
				t.Fatalf("%q leaked into reply: %q", bad, reply)
			}
		}
		if composer.BoxStateFor("agy", screen) != composer.BoxEmpty {
			t.Fatal("empty composer not empty", notice)
		}
		typed := strings.Replace(screen, "\n>\n", "\n> 新的問題\n", 1)
		if text, ok := composer.ComposerText("agy", typed); !ok || text != "新的問題" {
			t.Fatalf("composer text %q ok=%v", text, ok)
		}
	}
}
