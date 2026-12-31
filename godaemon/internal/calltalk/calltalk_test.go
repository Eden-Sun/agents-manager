package calltalk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/calltalk"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	sid  = "11111111-2222-4333-8444-555555555555"
	seed = `INSERT INTO projects(id,path,label,created_at) VALUES('p1','/p1','p1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','one','claude','tok','t');
INSERT INTO runs(id,bot_id,state,agent_status,started_at) VALUES('r1','b1','running','working','t');`
)

type hostShell struct {
	mu   sync.Mutex
	runs int
}

func (*hostShell) PortMode() ports.Mode { return ports.ModeLive }

func (h *hostShell) Exec(ctx context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	h.mu.Lock()
	h.runs++
	h.mu.Unlock()
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", cmd).Output()
	return ports.ExecResult{Stdout: string(out)}, err
}

func (*hostShell) WritePrivateFile(context.Context, ports.HostFence, string, []byte, os.FileMode) error {
	return os.ErrPermission
}

func (*hostShell) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, os.ErrPermission
}

type fileReader struct {
	site  transcript.Site
	roots []string
	skew  time.Duration
}

func (f fileReader) Read(ctx context.Context, _ db.Bot, _ db.Run, cur calltalk.Cursor) (calltalk.Batch, error) {
	got, err := transcript.ClaudeCallTalk(ctx, f.site, f.roots, sid, "", cur.Path, cur.Offset)
	return calltalk.Batch{Rows: got.Rows, Next: calltalk.Cursor{Path: got.Path, Offset: got.Offset}, Skew: f.skew}, err
}

type rig struct {
	heard string
	t     *testing.T
	store *db.CoreStore
	root  string
	log   string
	rec   *calltalk.Recorder
	stop  context.CancelFunc
	wg    *sync.WaitGroup

	mu    sync.Mutex
	clock time.Time
	sent  []db.Message
}

func newRig(t *testing.T, remote bool) *rig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, store: store, root: root, log: filepath.Join(root, "projects", "-work", sid+".jsonl"), clock: at("09:00:02")}
	if err := os.MkdirAll(filepath.Dir(g.log), 0o755); err != nil {
		t.Fatal(err)
	}
	g.restart(remote, 0)
	t.Cleanup(func() { g.stop(); g.wg.Wait() })
	return g
}

func (g *rig) restart(remote bool, skew time.Duration) {
	if g.stop != nil {
		g.stop()
		g.wg.Wait()
	}
	ctx, cancel := context.WithCancel(context.Background())
	wg := &sync.WaitGroup{}
	site := transcript.Site{Host: "local", Files: localfs.New()}
	if remote {
		site = transcript.Site{Host: "far", Exec: &hostShell{}}
	}
	g.stop, g.wg = cancel, wg
	g.rec = &calltalk.Recorder{
		Store: g.store, Reader: fileReader{site: site, roots: []string{g.root}, skew: skew},
		Now: func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.clock },
		Emit: func(_ context.Context, _ ports.BotID, m db.Message) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.sent = append(g.sent, m)
		},
		Go: func(_ context.Context, _ string, fn func(context.Context)) {
			wg.Add(1)
			go func() { defer wg.Done(); fn(ctx) }()
		},
		Timing: calltalk.Timing{Every: 10 * time.Millisecond, AfterEnd: 20 * time.Millisecond, GiveUp: time.Hour, ReadWithin: 10 * time.Second, SaveWithin: 10 * time.Second},
	}
}

func at(clock string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-01-05T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func (g *rig) append(names ...string) {
	g.t.Helper()
	f, err := os.OpenFile(g.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		g.t.Fatal(err)
	}
	defer f.Close()
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			g.t.Fatal(err)
		}
		if g.heard != "" {
			b = bytes.ReplaceAll(b, []byte("喂，聽得到嗎？"), []byte(g.heard))
		}
		if _, err := f.Write(b); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *rig) exec(query string, args ...any) {
	g.t.Helper()
	if err := g.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) block(call string) (rec calltalk.Record, m db.Message) {
	g.t.Helper()
	if err := g.store.Read(func(q db.CoreConn) error {
		got, err := db.Fetch[db.Message](context.Background(), q, calltalk.IDPrefix+call)
		if got != nil {
			m = *got
		}
		return err
	}); err != nil {
		g.t.Fatal(err)
	}
	if m.ID != "" {
		if err := json.Unmarshal([]byte(m.Content), &rec); err != nil {
			g.t.Fatal(err)
		}
	}
	return rec, m
}

func (g *rig) until(what string, call string, ok func(calltalk.Record) bool) calltalk.Record {
	g.t.Helper()
	var rec calltalk.Record
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if rec, _ = g.block(call); ok(rec) {
			return rec
		}
	}
	g.t.Fatalf("%s: %+v", what, rec)
	return rec
}

func said(rec calltalk.Record) []string {
	var out []string
	for _, l := range rec.Lines {
		out = append(out, l.Who+": "+l.Text)
	}
	return out
}

func lines(n int) func(calltalk.Record) bool {
	return func(r calltalk.Record) bool { return len(r.Lines) >= n }
}

func closed(r calltalk.Record) bool { return r.Type != "" && !r.Open }

var whole = []string{
	"user: 喂，聽得到嗎？", "claude: 聽得到，請說。", "user: 幫我看一下測試有沒有過。",
	"user: 順便問一下，今天要發版嗎？", "claude: 測試還在跑，跑完再告訴你。\n大約兩分鐘。",
}

func eachHost(t *testing.T, run func(t *testing.T, remote bool)) {
	t.Run("local", func(t *testing.T) { run(t, false) })
	t.Run("remote", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("remote bots are on Unix hosts")
		}
		run(t, true)
	})
}

func TestTheTalkOfACallIsOneMarkedBlock(t *testing.T) {
	eachHost(t, func(t *testing.T, remote bool) {
		g := newRig(t, remote)
		g.restart(remote, 0)
		ctx := context.Background()
		g.append("call-live.jsonl")
		g.rec.Started(ctx, "b1", "r1", "c1", at("09:00:02"))
		live := g.until("the live lines", "c1", lines(3))
		if live.EndedAt != nil || !live.Open || !slices.Equal(said(live), whole[:3]) {
			t.Fatalf("live %+v", live)
		}
		g.rec.Ended("c1", at("09:00:30"))
		ended, _ := g.block("c1")
		if ended.EndedAt == nil || *ended.EndedAt != "2026-01-05T09:00:30.000Z" || !ended.Open {
			t.Fatalf("the block must close at once and still wait for lines Claude Code writes late: %+v", ended)
		}
		g.append("call-late.jsonl")
		g.until("the lines written after the call", "c1", lines(5))
		g.exec("UPDATE runs SET agent_status='idle' WHERE id='r1'")
		done := g.until("the closed block", "c1", closed)
		if !slices.Equal(said(done), whole) || done.Interrupted {
			t.Fatalf("done %q", said(done))
		}
		_, m := g.block("c1")
		if m.Role != "system" || m.Source != "system" || m.TurnID != nil || !strings.HasPrefix(m.Content, `{"type":"voice_call","notice":"TALK FROM A VOICE CALL`) || !strings.Contains(done.Notice, "NOT USER INPUT") {
			t.Fatalf("the block is not marked as talk: %+v", m)
		}
		var others int
		if err := g.store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT (SELECT COUNT(*) FROM messages WHERE id <> 'call:c1') + (SELECT COUNT(*) FROM turns)")
			if err != nil {
				return err
			}
			defer rows.Close()
			rows.Next()
			return rows.Scan(&others)
		}); err != nil || others != 0 {
			t.Fatalf("talk made %d other messages or turns, %v", others, err)
		}
	})
}

func TestTheNameSpokenByAGManIsNotTheUsers(t *testing.T) {
	for _, late := range []bool{false, true} {
		g := newRig(t, false)
		g.heard = "在这场会议里，你的名字是若姬。"
		g.restart(false, 0)
		if !late {
			g.append("call-live.jsonl")
		}
		g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
		if !late {
			g.until("the live lines", "c1", lines(3))
		}
		spoken := at("09:00:03").Add(100 * time.Millisecond)
		g.rec.Introduced("c1", "弱雞", "", spoken.Add(-2*time.Second), spoken.Add(500*time.Millisecond))
		g.rec.Introduced("other", "弱雞", "", spoken, spoken)
		if late {
			g.append("call-live.jsonl")
		}
		got := g.until("the mark", "c1", func(r calltalk.Record) bool {
			return len(r.Lines) >= 3 && slices.ContainsFunc(r.Lines, func(l calltalk.Line) bool { return l.Who == calltalk.WhoAGM })
		})
		n := 0
		for i, l := range got.Lines {
			if l.Who == calltalk.WhoAGM {
				n++
				if said, _ := time.Parse(time.RFC3339Nano, l.At); !said.Equal(spoken) {
					t.Errorf("line %d is marked", i)
				}
			}
		}
		if n != 1 {
			t.Errorf("%d lines are marked", n)
		}
	}
}

func TestARequestRightAfterTheNameStaysTheUsers(t *testing.T) {
	g := newRig(t, false)
	g.restart(false, 0)
	g.append("call-live.jsonl")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	spoken := at("09:00:03").Add(100 * time.Millisecond)
	g.rec.Introduced("c1", "弱雞", "", spoken.Add(-2*time.Second), spoken.Add(500*time.Millisecond))
	for _, l := range g.until("the live lines", "c1", lines(3)).Lines {
		if l.Who == calltalk.WhoAGM {
			t.Errorf("%q is marked as the introduction", l.Text)
		}
	}
}

func TestStyleSpokenByAGManIsMarkedAndLaterUserLineStaysTheUsers(t *testing.T) {
	const style = "請用柔和的女聲，用台灣的說法"
	g := newRig(t, false)
	g.heard = "请用柔和的女声，用台湾的说法，"
	g.restart(false, 0)
	g.append("call-live.jsonl")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	g.until("the live lines", "c1", lines(3))
	spoken := at("09:00:03").Add(100 * time.Millisecond)
	g.rec.Introduced("c1", "弱雞", style, spoken.Add(-2*time.Second), spoken.Add(500*time.Millisecond))
	got := g.until("the style mark", "c1", func(r calltalk.Record) bool {
		return len(r.Lines) >= 3 && slices.ContainsFunc(r.Lines, func(l calltalk.Line) bool { return l.Who == calltalk.WhoAGM })
	})
	marked := 0
	for _, l := range got.Lines {
		if l.Who == calltalk.WhoAGM {
			marked++
		}
	}
	if marked != 1 {
		t.Errorf("marked %d lines, want 1", marked)
	}
	g2 := newRig(t, false)
	g2.heard = "请用柔和的女声，用台湾的说法，"
	g2.restart(false, 0)
	g2.append("call-live.jsonl")
	g2.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	g2.until("the live lines", "c1", lines(3))
	g2.rec.Introduced("c1", "弱雞", style, spoken.Add(-40*time.Second), spoken.Add(-30*time.Second))
	for _, l := range g2.until("later user line", "c1", lines(3)).Lines {
		if l.Who == calltalk.WhoAGM {
			t.Errorf("later user line %q was marked as AG Man", l.Text)
		}
	}
}

func TestReadingTheTranscriptAgainAddsNothingTwice(t *testing.T) {
	eachHost(t, func(t *testing.T, remote bool) {
		g := newRig(t, remote)
		g.append("call-live.jsonl")
		g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
		g.until("the live lines", "c1", lines(3))
		g.append("call-live.jsonl", "call-late.jsonl", "call-late.jsonl")
		g.until("the later lines", "c1", lines(5))
		if err := os.WriteFile(g.log, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		g.append("call-late.jsonl")
		time.Sleep(100 * time.Millisecond)
		if rec, _ := g.block("c1"); !slices.Equal(said(rec), whole) {
			t.Fatalf("lines %q", said(rec))
		}
	})
}

func TestACallCutByARestartClosesAndKeepsWhatWasSaid(t *testing.T) {
	eachHost(t, func(t *testing.T, remote bool) {
		g := newRig(t, remote)
		ctx := context.Background()
		g.append("call-live.jsonl")
		g.rec.Started(ctx, "b1", "r1", "c1", at("09:00:02"))
		g.until("the live lines", "c1", lines(3))
		g.restart(remote, 0)
		g.append("call-late.jsonl")
		g.exec("UPDATE runs SET state='exited', agent_status='unknown' WHERE id='r1'")
		g.clock = at("09:30:00")
		if err := g.rec.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if rec, _ := g.block("c1"); rec.EndedAt == nil || !rec.Interrupted {
			t.Fatalf("the block must be closed at once: %+v", rec)
		}
		rec := g.until("the closed block", "c1", closed)
		if !slices.Equal(said(rec), whole) || *rec.EndedAt != "2026-01-05T09:00:21.000Z" {
			t.Fatalf("ended %s lines %q", *rec.EndedAt, said(rec))
		}
		g.mu.Lock()
		n := len(g.sent)
		g.mu.Unlock()
		if err := g.rec.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		g.wg.Wait()
		if g.mu.Lock(); len(g.sent) != n {
			t.Error("a closed block was opened again")
		}
		g.mu.Unlock()
	})
}

func TestTheNextCallKeepsItsOwnLines(t *testing.T) {
	g := newRig(t, false)
	ctx := context.Background()
	g.append("call-live.jsonl")
	g.rec.Started(ctx, "b1", "r1", "c0", at("08:09:59"))
	g.rec.Ended("c0", at("08:10:05"))
	g.rec.Started(ctx, "b1", "r1", "c1", at("09:00:02"))
	g.until("the second call", "c1", lines(3))
	g.exec("UPDATE runs SET agent_status='idle' WHERE id='r1'")
	if first := g.until("the first call", "c0", closed); !slices.Equal(said(first), []string{"user: 這是上一通電話說的話。", "claude: 這是上一通電話的回答。"}) {
		t.Fatalf("first call %q", said(first))
	}
	if second, _ := g.block("c1"); !slices.Equal(said(second), whole[:3]) {
		t.Fatalf("second call %q", said(second))
	}
}

func TestAHostWithAWrongClockStillGetsItsLines(t *testing.T) {
	g := newRig(t, true)
	g.restart(true, -40*time.Second)
	g.append("call-live.jsonl")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:42"))
	rec := g.until("the live lines", "c1", lines(3))
	if rec.Lines[0].At != "2026-01-05T09:00:43.100Z" {
		t.Fatalf("times are not on this host's clock: %s", rec.Lines[0].At)
	}
}

func TestADeletedBlockIsNotWrittenAgain(t *testing.T) {
	g := newRig(t, false)
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	g.exec("DELETE FROM messages WHERE id='call:c1'")
	g.append("call-live.jsonl")
	g.wg.Wait()
	if _, m := g.block("c1"); m.ID != "" {
		t.Fatal("the block came back")
	}
}

func TestSpokenWordsStayOutOfTheLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	g := newRig(t, false)
	g.append("call-live.jsonl")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	g.until("the live lines", "c1", lines(3))
	g.rec.Timing.SaveWithin = -time.Second
	g.append("call-late.jsonl")
	time.Sleep(60 * time.Millisecond)
	g.stop()
	g.wg.Wait()
	for _, l := range whole {
		if _, text, _ := strings.Cut(l, ": "); strings.Contains(buf.String(), strings.Split(text, "\n")[0]) {
			t.Fatalf("the log has spoken words: %s", buf.String())
		}
	}
}

func TestParseTakesOnlyTalkRows(t *testing.T) {
	row := func(edit func(m map[string]any)) string {
		m := map[string]any{"type": "system", "subtype": "voice_call_talk", "uuid": "u1", "timestamp": "2026-01-05T09:00:04.000Z",
			"origin": map[string]any{"kind": "voice-call", "saidAt": "2026-01-05T09:00:03.000Z"}, "content": "User (voice): 好"}
		edit(m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	for name, edit := range map[string]func(map[string]any){
		"user row":        func(m map[string]any) { m["type"] = "user" },
		"other subtype":   func(m map[string]any) { m["subtype"] = "informational" },
		"other origin":    func(m map[string]any) { m["origin"] = map[string]any{"kind": "human"} },
		"no speaker":      func(m map[string]any) { m["content"] = "hello" },
		"content objects": func(m map[string]any) { m["content"] = []any{map[string]any{"type": "text"}} },
		"empty line":      func(m map[string]any) { m["content"] = "User (voice):  " },
	} {
		if got := calltalk.Parse(row(edit)); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	got := calltalk.Parse(row(func(m map[string]any) { m["content"] = "User (voice): 一\nClaude (voice): 二\n還有" }))
	if len(got) != 2 || got[0].At != "2026-01-05T09:00:03.000Z" || got[1].ID == got[0].ID || got[1].Text != "二\n還有" {
		t.Errorf("two speakers %+v", got)
	}
}

func TestATimingClaimIsSavedWithoutANewLineAndAtHangUp(t *testing.T) {
	for _, hangUp := range []bool{false, true} {
		g := newRig(t, false)
		g.heard = "请指说开。"
		g.restart(false, 0)
		g.clock = at("09:00:03")
		g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
		g.append("call-live.jsonl")
		first := g.until("the live lines", "c1", lines(3)).Lines[0]
		spoken, err := time.Parse(time.RFC3339Nano, first.At)
		if err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.clock = spoken
		g.mu.Unlock()
		g.rec.Cued("c1", spoken.Add(-2500*time.Millisecond), spoken.Add(-500*time.Millisecond), func() time.Time { return time.Time{} })
		time.Sleep(50 * time.Millisecond)
		if rec, _ := g.block("c1"); rec.Lines[0].Who != calltalk.WhoUser {
			t.Fatal("claimed before the slack passed")
		}
		if hangUp {
			g.rec.Ended("c1", spoken)
			if rec, _ := g.block("c1"); rec.Lines[0].Who != calltalk.WhoAGM {
				t.Fatalf("hang-up did not decide: %+v", rec.Lines[0])
			}
			continue
		}
		g.mu.Lock()
		g.clock = spoken.Add(time.Second)
		g.mu.Unlock()
		g.until("the claim", "c1", func(r calltalk.Record) bool { return r.Lines[0].Who == calltalk.WhoAGM })
	}
}

func TestTheOpeningLineIsSavedOnceAsAGMsWithoutANewTranscriptLine(t *testing.T) {
	g := newRig(t, false)
	g.restart(false, 0)
	g.clock = at("09:00:03")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	g.rec.Lined("c1", "主人你好", at("09:00:02.500"))
	g.rec.Lined("c1", "主人你好", at("09:00:02.900"))
	got := g.until("the line", "c1", lines(1))
	if l := got.Lines[0]; l.Who != calltalk.WhoAGM || l.Text != "主人你好" || l.At != "2026-01-05T09:00:02.500Z" {
		t.Fatalf("%+v", l)
	}
	g.rec.Ended("c1", at("09:00:09"))
	if rec, _ := g.block("c1"); len(rec.Lines) != 1 {
		t.Fatalf("%+v", rec.Lines)
	}
}

func TestAMarkAfterTheEndReachesTheSavedRecord(t *testing.T) {
	g := newRig(t, false)
	g.append("call-live.jsonl")
	g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
	heard := g.until("the live lines", "c1", lines(3)).Lines[1]
	spoken, err := time.Parse(time.RFC3339Nano, heard.At)
	if err != nil {
		t.Fatal(err)
	}
	g.rec.Ended("c1", at("09:00:30"))
	g.rec.Delivered("c1", 1, heard.Text, spoken, "dropped", "off")
	g.until("the late mark", "c1", func(r calltalk.Record) bool { return r.Lines[1].Delivery == "dropped" })
	g.mu.Lock()
	g.clock = at("11:00:00")
	g.mu.Unlock()
	g.wg.Wait()
	if rec, _ := g.block("c1"); rec.Open || rec.Lines[1].Delivery != "dropped" {
		t.Fatalf("%+v", rec)
	}
	if g.rec.Held() != 0 {
		t.Fatal("the session is still held")
	}
}

func TestASessionThatCannotBeSavedIsNotHeld(t *testing.T) {
	for _, ended := range []bool{false, true} {
		g := newRig(t, false)
		g.rec.Started(context.Background(), "b1", "r1", "c1", at("09:00:02"))
		g.exec("DELETE FROM messages WHERE id='call:c1'")
		if ended {
			g.rec.Ended("c1", at("09:00:30"))
		} else {
			g.append("call-live.jsonl")
		}
		g.wg.Wait()
		g.rec.Ended("c1", at("09:00:30"))
		if n := g.rec.Held(); n != 0 {
			t.Fatal("held", n, ended)
		}
	}
}
