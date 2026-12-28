package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func agyStep(idx int, ty, status, content string) string {
	return `{"step_index":` + strconv.Itoa(idx) + `,"source":"MODEL","type":"` + ty + `","status":"` + status + `","content":` + quoteJSON(content) + `}`
}

func agyUser(idx int, text string) string {
	return `{"step_index":` + strconv.Itoa(idx) + `,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":` + quoteJSON("<USER_REQUEST>\n"+text+"\n</USER_REQUEST>") + `}`
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestKnownConversationWinsWhileOpenOtherwiseNewestFree(t *testing.T) {
	base := time.Unix(0, 0)
	at := func(s int) (time.Time, bool) { return base.Add(time.Duration(s) * time.Second), true }
	mtime := func(id string) (time.Time, bool) {
		switch id {
		case "a":
			return at(10)
		case "b":
			return at(30)
		}
		return time.Time{}, false
	}
	open := []string{"a", "b", "c"}
	known := func(s string) *string { return &s }
	none := map[string]bool{}
	if got, ok := AgyPickConversation(open, known("a"), none, mtime); !ok || got != "a" {
		t.Fatalf("記過而且還開著：不換，got %q %v", got, ok)
	}
	if got, ok := AgyPickConversation(open, known("gone"), none, mtime); !ok || got != "b" {
		t.Fatalf("記的那段已經關了（/clear）：取最新的，got %q %v", got, ok)
	}
	if got, ok := AgyPickConversation(open, nil, map[string]bool{"b": true}, mtime); !ok || got != "a" {
		t.Fatalf("別的 run 綁走的不給，got %q %v", got, ok)
	}
	if _, ok := AgyPickConversation([]string{"c"}, nil, none, mtime); ok {
		t.Fatal("沒有紀錄檔的不算")
	}
	if _, ok := AgyPickConversation(nil, nil, none, mtime); ok {
		t.Fatal("沒有對話")
	}
}

func TestAgyConversationFromLinkAcceptsDBAndSidecars(t *testing.T) {
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, suf := range []string{".db", ".db-wal", ".db-shm"} {
		got, ok := AgyConversationFromLink("/home/u/.gemini/antigravity-cli/conversations/" + id + suf)
		if !ok || got != id {
			t.Fatalf("%s: got %q %v", suf, got, ok)
		}
	}
	for _, bad := range []string{"/home/u/x/" + id + ".db", "/home/u/.gemini/antigravity-cli/conversations/" + id + ".txt", "/home/u/.gemini/antigravity-cli/conversations/a_b.db"} {
		if _, ok := AgyConversationFromLink(bad); ok {
			t.Fatalf("should reject %q", bad)
		}
	}
}

func TestParseLsofAndMtimes(t *testing.T) {
	out := "p123\nn/home/u/.gemini/antigravity-cli/conversations/c1.db\nn/home/u/.gemini/antigravity-cli/conversations/c1.db-wal\nn/x\n"
	if got := ParseLsofConversations(out); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("lsof: %v", got)
	}
	m := ParseMtimes("c1 1700000000\nbad line\nc2 x\n")
	if len(m) != 1 || !m["c1"].Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("mtimes: %v", m)
	}
}

func TestParseAgyTurnsPairsEachUserStepWithItsLastReply(t *testing.T) {
	text := agyUser(0, "第一問") + "\n" +
		agyStep(1, "PLANNER_RESPONSE", "DONE", "先讀檔") + "\n" +
		agyStep(2, "PLANNER_RESPONSE", "DONE", "第一答") + "\n" +
		agyUser(3, "第二問") + "\n" +
		agyStep(4, "PLANNER_RESPONSE", "RUNNING", "寫到一半") + "\n"
	turns := ParseAgyTurns(text)
	if len(turns) != 2 {
		t.Fatalf("%+v", turns)
	}
	if turns[0].StepIndex != 0 || turns[0].Prompt != "第一問" || turns[0].Reply == nil || *turns[0].Reply != "第一答" || !turns[0].Closed {
		t.Fatalf("first: %+v", turns[0])
	}
	if turns[1].StepIndex != 3 || turns[1].Closed || turns[1].Reply != nil {
		t.Fatalf("running reply must not count: %+v", turns[1])
	}
}

func TestParseAgyTurnsClosesByNextPromptAndKeepsToolTailOpen(t *testing.T) {
	text := agyUser(0, "問一") + "\n" +
		agyStep(1, "PLANNER_RESPONSE", "DONE", "答一") + "\n" +
		agyStep(2, "RUN_COMMAND", "DONE", "ls") + "\n" +
		agyUser(3, "問二") + "\n"
	turns := ParseAgyTurns(text)
	if len(turns) != 2 {
		t.Fatalf("%+v", turns)
	}
	if !turns[0].Closed || turns[0].Reply == nil || *turns[0].Reply != "答一" {
		t.Fatalf("被下一問接走：結束了，回覆還是答一：%+v", turns[0])
	}
	if turns[1].Closed {
		t.Fatalf("檔尾只有 user：還沒結束：%+v", turns[1])
	}
}

func TestParseAgyTurnsSkipsUndecodableLines(t *testing.T) {
	text := "not json\n" + agyUser(7, "問") + "\n" + "{broken\n" + agyStep(8, "PLANNER_RESPONSE", "DONE", "答") + "\n"
	turns := ParseAgyTurns(text)
	if len(turns) != 1 || turns[0].StepIndex != 7 || turns[0].Reply == nil || *turns[0].Reply != "答" {
		t.Fatalf("%+v", turns)
	}
}

func TestAgyOpenConversationsLocalReadsOwnProcessFDs(t *testing.T) {
	home := t.TempDir()
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, id+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	site := Site{Host: "local", Files: localfs.New()}
	ids, err := AgyOpenConversations(context.Background(), site, []int32{int32(os.Getpid())})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != id {
		t.Fatalf("open conversations: %v", ids)
	}
}

func TestAgyAnnotationsArchivedOnlyMatchesTheFieldLine(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"title:\"x\"\narchived: true\n", true},
		{"archived:true", true},
		{"title:\"x\"\n", false},
		{"", false},
		{"title:\"archived: true\"\n", false},
		{"archived: false\n", false},
		{"  archived: true  \n", true},
	} {
		if got := AgyAnnotationsArchived(c.in); got != c.want {
			t.Fatalf("%q: got %v want %v", c.in, got, c.want)
		}
	}
}

func TestAgyTranscriptPathAndRecordedOverride(t *testing.T) {
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	want := "/h/.gemini/antigravity-cli/brain/" + id + "/.system_generated/logs/transcript_full.jsonl"
	if got := AgyPathOf("/h", "", id, true); got != want {
		t.Fatalf("default: %q", got)
	}
	recorded := "/h/.gemini/antigravity-cli/brain/" + id + "/.system_generated/logs/transcript_full.jsonl"
	if got := AgyPathOf("/elsewhere", recorded, id, true); got != recorded {
		t.Fatalf("recorded local path should win when it names the conversation: %q", got)
	}
	if got := AgyPathOf("/elsewhere", recorded, id, false); got == recorded {
		t.Fatal("remote paths never trust the recorded local path")
	}
}

type lsofStubExec struct {
	ports.HostExecPort
	gotScript   string
	hasDeadline bool
	out         string
}

func (e *lsofStubExec) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	e.gotScript = script
	_, e.hasDeadline = ctx.Deadline()
	return ports.ExecResult{Stdout: e.out}, nil
}

func TestAgyLsofOpenConversationsBoundsTimeAndFiltersPIDs(t *testing.T) {
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	ex := &lsofStubExec{out: "p42\nn/Users/u/.gemini/antigravity-cli/conversations/" + id + ".db\n"}
	site := Site{Host: "local", Exec: ex}
	ids, err := agyLsofOpenConversations(context.Background(), site, []int32{0, -1, 42, 99})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != id {
		t.Fatalf("ids = %v", ids)
	}
	if ex.gotScript != "lsof -nP -Fn -p 42,99 2>/dev/null; :" {
		t.Fatalf("script = %q", ex.gotScript)
	}
	if !ex.hasDeadline {
		t.Fatal("lsof call must be bounded by a deadline")
	}
	empty, err := agyLsofOpenConversations(context.Background(), site, []int32{0, -5})
	if err != nil || len(empty) != 0 {
		t.Fatalf("non-positive pids: %v %v", empty, err)
	}
}
