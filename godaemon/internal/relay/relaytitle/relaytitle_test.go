package relaytitle

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

const role = "你是 X 的執行者，禁止開子 agent。"

func TestADoneSentenceIsSkippedAndTheIssueLeads(t *testing.T) {
	p := role + "#2302／#2303 已合入 main。接著做你回報的兩個缺口，#2309（worktree /home/u/wt）"
	if got := Title(p); !strings.HasPrefix(got, "#2309 ") {
		t.Fatal(got)
	}
}

func TestAnAbsolutePathIsCutToItsFileName(t *testing.T) {
	got := Title(role + "做一個量測與試拆任務：規格 /a/b/task-test-build-split.md，要點如下。")
	if strings.Contains(got, "/a/b") || !strings.Contains(got, "task-test-build-split.md") {
		t.Fatal(got)
	}
}

func TestAnIssueSentenceLeadsTheTitle(t *testing.T) {
	if got := Title(role + "#2308 驗收：做法與偏離都接受。其餘照舊。"); got != "#2308 驗收：做法與偏離都接受" {
		t.Fatal(got)
	}
}

func TestMergedAndClosedWordsDropTheirSentence(t *testing.T) {
	if got := Title("已合併 #2100 的改動。已關閉舊票。檢查 web 的列表"); got != "檢查 web 的列表" {
		t.Fatal(got)
	}
}

func TestAURLIsKeptWhole(t *testing.T) {
	if got := Title(role + "看 https://github.com/a/b/pull/12 的 CI 結果。"); !strings.HasPrefix(got, "看 https://github.com/a/b/pull/12") {
		t.Fatal(got)
	}
}

func TestWhenEverySentenceIsDroppedTheFirstLineIsUsed(t *testing.T) {
	if got := Title("你是 X 的執行者。\n已合入 main。"); got != "你是 X 的執行者。" {
		t.Fatal(got)
	}
}

func TestLongTitlesAreCutByCharactersNotBytes(t *testing.T) {
	got := Title(strings.Repeat("測", 200))
	if utf8.RuneCountInString(got) != 80 || !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
}

func TestABarePromptKeepsItsText(t *testing.T) {
	if got := Title("看一下 agy 的登入狀態"); got != "看一下 agy 的登入狀態" {
		t.Fatal(got)
	}
	if got := Title("   "); got != "" {
		t.Fatalf("%q", got)
	}
}

func TestEdgeCasesMatchRust(t *testing.T) {
	for in, want := range map[string]string{
		"看 /":          "看 /",
		"整理\r\n下一步":    "整理",
		"修 #12a 與 #34": "#12 修 a 與 #34",
		"#":            "#",
		"「/x/y/z.md」":  "「z.md」",
		"a/b/c 不是路徑":   "a/b/c 不是路徑",
		"已上線。\n\n  第二行  多空白 ": "第二行 多空白",
	} {
		if got := Title(in); got != want {
			t.Errorf("Title(%q)=%q want %q", in, got, want)
		}
	}
}

func TestConstantsMatchRust(t *testing.T) {
	b, err := os.ReadFile("../../../../daemon/src/relay_title.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, lit := range []string{
		"const TITLE_MAX: usize = 80;",
		`const DONE_WORDS: [&str; 4] = ["已合入", "已合併", "已上線", "已關閉"];`,
		`.split(['。', '\n'])`,
		`!s.starts_with("你是")`,
		`c.is_whitespace() || "（(「\"'` + "`" + `：，,".contains(c)`,
		`c.is_whitespace() || "，。、）)」\"'` + "`" + `,;；（(".contains(c)`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("relay_title.rs drifted: %s", lit)
		}
	}
}

func TestAPathEndsAtTheFirstPunctuationNotAtTheEndOfTheText(t *testing.T) {
	if got := shortenPaths("修 /x/y.go，再看 /a/b.rs 跟其他"); got != "修 y.go，再看 b.rs 跟其他" {
		t.Fatal(got)
	}
}
