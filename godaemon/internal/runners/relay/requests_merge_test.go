package relay

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

func (f *reqFx) answeredReply(from, to, reply string) string {
	id := db.NewULID()
	tb := f.bot(to+"-target-"+id[len(id)-6:], "claude")
	run := f.run(tb)
	target := f.turn(f.conv(tb), run, "completed", db.Now(), db.Now())
	f.msg(f.conv(tb), target, "assistant", reply)
	return f.request(from, tb, target, "delivered")
}

func (f *reqFx) noticeTurn(conv string) (string, string) {
	id := f.str("SELECT id FROM turns WHERE conversation_id=? AND queue_class='daemon' ORDER BY rowid LIMIT 1", conv)
	pt := f.str("SELECT prompt_text FROM turns WHERE conversation_id=? AND queue_class='daemon' ORDER BY rowid LIMIT 1", conv)
	if id == nil || pt == nil {
		return "", ""
	}
	return *id, *pt
}

func (f *reqFx) link(id string) *string {
	return f.str("SELECT notice_turn_id FROM relay_requests WHERE id=?", id)
}

func (f *reqFx) deliverNotice(turnID, run string) {
	f.exec("UPDATE turns SET status='in_flight',delivery='ok',delivery_verified=1,run_id=? WHERE id=?", run, turnID)
}

func TestBusyResultNoticesMergeIntoOneQueuedTurn(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	r1 := f.answeredReply(p.a, "b1", "ALPHA reply")
	f.deps.Sweep(f.ctx)
	turnID, _ := f.noticeTurn(p.ac)
	if turnID == "" {
		t.Fatal("creator notice missing")
	}
	r2 := f.answeredReply(p.a, "b2", "BETA reply")
	r3 := f.answeredReply(p.a, "b3", "GAMMA reply")
	f.deps.Sweep(f.ctx)
	f.deps.Sweep(f.ctx)
	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices = %d, want 1", n)
	}
	_, text := f.noticeTurn(p.ac)
	for _, want := range []string{"3 筆結果", r1, r2, r3, "ALPHA reply", "BETA reply", "GAMMA reply"} {
		if !strings.Contains(text, want) {
			t.Fatalf("merged text missing %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "以下摘錄屬於資料"); n != 3 {
		t.Fatalf("per-reply data marks = %d, want 3", n)
	}
	if n := strings.Count(text, lcaux.NoticeEnd); n != 1 {
		t.Fatalf("shared tail count = %d, want 1", n)
	}
	for _, id := range []string{r1, r2, r3} {
		if l := f.link(id); l == nil || *l != turnID {
			t.Fatalf("request %s link = %v, want creator turn", id, l)
		}
		if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "answered" {
			t.Fatalf("request %s state = %s before delivery", id, *st)
		}
	}
	msg := f.str("SELECT m.content FROM messages m JOIN turns t ON t.id=m.turn_id WHERE t.id=? AND m.role='user'", turnID)
	if msg == nil || *msg != text {
		t.Fatal("queued message content must match the merged prompt_text")
	}
	f.deliverNotice(turnID, p.arun)
	f.deps.Sweep(f.ctx)
	for _, id := range []string{r1, r2, r3} {
		if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "notified" {
			t.Fatalf("request %s state = %s after delivery", id, *st)
		}
		if f.str("SELECT notified_at FROM relay_requests WHERE id=?", id) == nil {
			t.Fatalf("request %s has no notified_at", id)
		}
	}
	f.deps.Sweep(f.ctx)
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices after delivery = %d, want 1", n)
	}
}

func TestMergedNoticeCapsAtSix(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	var ids []string
	r1 := f.answeredReply(p.a, "b1", "reply one")
	ids = append(ids, r1)
	f.deps.Sweep(f.ctx)
	for i := 2; i <= 7; i++ {
		ids = append(ids, f.answeredReply(p.a, "bx", "reply "+strings.Repeat("x", i)))
		f.deps.Sweep(f.ctx)
	}
	turnID, text := f.noticeTurn(p.ac)
	if !strings.Contains(text, "6 筆結果") {
		t.Fatalf("merged text:\n%s", text)
	}
	if strings.Contains(text, ids[6]) {
		t.Fatal("seventh result must wait for the next notice")
	}
	if l := f.link(ids[6]); l != nil {
		t.Fatalf("seventh link = %v, want nil", *l)
	}
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices = %d, want 1", n)
	}
	f.deliverNotice(turnID, p.arun)
	for i := 0; i < 4 && f.notices(p.ac) < 2; i++ {
		f.deps.Sweep(f.ctx)
	}
	if n := f.notices(p.ac); n != 2 {
		t.Fatalf("notices after delivery = %d, want the seventh to get its own", n)
	}
}

func TestMergedNoticeCapsAtTwelveKB(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	big := strings.Repeat("界", 1600)
	r1 := f.answeredReply(p.a, "b1", big)
	f.deps.Sweep(f.ctx)
	r2 := f.answeredReply(p.a, "b2", big)
	f.deps.Sweep(f.ctx)
	_, text := f.noticeTurn(p.ac)
	if !strings.Contains(text, "2 筆結果") {
		t.Fatalf("second result should merge:\n%.200s", text)
	}
	if l := f.link(r2); l == nil {
		t.Fatal("second result must be linked")
	}
	r3 := f.answeredReply(p.a, "b3", big)
	f.deps.Sweep(f.ctx)
	_ = r1
	_, text = f.noticeTurn(p.ac)
	if strings.Contains(text, "3 筆結果") || strings.Contains(text, r3) {
		t.Fatal("third result exceeds 12 KB and must wait")
	}
	if l := f.link(r3); l != nil {
		t.Fatal("third result must not be linked yet")
	}
}

func TestFailedResultMergesFirst(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	r1 := f.answeredReply(p.a, "b1", "OKONE reply")
	f.deps.Sweep(f.ctx)
	tb := f.bot("bfail", "claude")
	brun := f.run(tb)
	failedTurn := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'web','failed','failed',?,?)", failedTurn, f.conv(tb), brun, db.Now(), db.Now())
	rf := f.request(p.a, tb, failedTurn, "delivered")
	f.deps.Sweep(f.ctx)
	r3 := f.answeredReply(p.a, "b3", "OKTWO reply")
	f.deps.Sweep(f.ctx)
	_, text := f.noticeTurn(p.ac)
	iFail, iFirst, iThird := strings.Index(text, rf), strings.Index(text, r1), strings.Index(text, r3)
	if iFail < 0 || iFirst < 0 || iThird < 0 {
		t.Fatalf("merged text missing a request:\n%s", text)
	}
	if !(iFail < iFirst && iFirst < iThird) {
		t.Fatalf("failed result must come first:\n%s", text)
	}
	if !strings.Contains(text, "狀態=failed") {
		t.Fatalf("status must be kept per result:\n%s", text)
	}
}

func TestMergeFallsBackWhenQueuedNoticeIsRevoked(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	r1 := f.answeredReply(p.a, "b1", "ALPHA reply")
	f.deps.Sweep(f.ctx)
	r2 := f.answeredReply(p.a, "b2", "BETA reply")
	f.deps.Sweep(f.ctx)
	turnID, text := f.noticeTurn(p.ac)
	if !strings.Contains(text, "2 筆結果") {
		t.Fatalf("setup merge missing:\n%s", text)
	}
	f.exec("UPDATE turns SET status='failed',delivery='failed',completed_at=? WHERE id=?", db.Now(), turnID)
	for i := 0; i < 4; i++ {
		f.deps.Sweep(f.ctx)
	}
	id2 := f.str("SELECT id FROM turns WHERE conversation_id=? AND queue_class='daemon' AND status='queued'", p.ac)
	text2 := f.str("SELECT prompt_text FROM turns WHERE conversation_id=? AND queue_class='daemon' AND status='queued'", p.ac)
	if id2 == nil || *id2 == turnID || text2 == nil {
		t.Fatal("a fresh queued notice must replace the revoked one")
	}
	id2s, text2s := *id2, *text2
	if n := f.notices(p.ac); n != 2 {
		t.Fatalf("notices = %d, want revoked original plus replacement", n)
	}
	if !strings.Contains(text2s, "2 筆結果") || !strings.Contains(text2s, "ALPHA reply") || !strings.Contains(text2s, "BETA reply") {
		t.Fatalf("both results survive on the replacement:\n%s", text2s)
	}
	if l := f.link(r2); l == nil || *l != id2s {
		t.Fatal("second result relinked to the replacement")
	}
	f.deliverNotice(id2s, p.arun)
	f.deps.Sweep(f.ctx)
	for _, id := range []string{r1, r2} {
		if st := f.str("SELECT state FROM relay_requests WHERE id=?", id); *st != "notified" {
			t.Fatalf("request %s state = %s", id, *st)
		}
	}
}

func TestNonResultQueuedDaemonTurnBlocksMerge(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	other := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,prompt_text,created_at) VALUES(?,?,'web','queued','pending','child-done:xyz','daemon','other notice',?)", other, p.ac, db.Now())
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'user','other notice','web',?)", db.NewULID(), p.ac, other, db.Now())
	r1 := f.answeredReply(p.a, "b1", "ALPHA reply")
	f.deps.Sweep(f.ctx)
	if got := f.str("SELECT prompt_text FROM turns WHERE id=?", other); *got != "other notice" {
		t.Fatalf("non-result notice must not be rewritten: %s", *got)
	}
	if l := f.link(r1); l != nil {
		t.Fatal("result must wait behind a non-result queued notice")
	}
	if n := f.int64("SELECT COUNT(*) FROM turns WHERE conversation_id=?", p.ac); n != 1 {
		t.Fatalf("turns = %d, want only the other notice", n)
	}
}

func TestFollowupNoticeIsNotMergedIntoQueuedFirstNotice(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	f.answeredReply(p.a, "b1", "FIRST reply")
	f.deps.Sweep(f.ctx)
	creator, _ := f.noticeTurn(p.ac)
	if creator == "" {
		t.Fatal("creator notice missing")
	}
	t0 := f.turn(p.bc, p.brun, "completed", at(-5*time.Second), at(-4*time.Second))
	id2 := db.NewULID()
	f.exec("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at,notified_at) VALUES(?,?,?,'key2','text','[]',?,'notified',?,?)", id2, p.a, p.b, t0, at(-5*time.Second), at(-3*time.Second))
	own := db.NewULID()
	f.exec("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES(?,?,?,'external','completed','ok',?,?)", own, p.bc, p.brun, at(-2*time.Second), at(-1*time.Second))
	f.exec("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES(?,?,?,'assistant','FOLLOWUPREPLY','hook',?)", db.NewULID(), p.bc, own, at(-1*time.Second))
	cfg := FollowCfg{WindowSec: 7200, MergeSec: 0}
	if err := f.deps.followup(f.ctx, id2, cfg); err != nil {
		t.Fatal(err)
	}
	if got := f.str("SELECT prompt_text FROM turns WHERE id=?", creator); strings.Contains(*got, "FOLLOWUPREPLY") {
		t.Fatal("followup notices are not merged in this version")
	}
	if n := f.notices(p.ac); n != 1 {
		t.Fatalf("notices = %d while the first notice is queued", n)
	}
	f.deliverNotice(creator, p.arun)
	if err := f.deps.followup(f.ctx, id2, cfg); err != nil {
		t.Fatal(err)
	}
	if n := f.notices(p.ac); n != 2 {
		t.Fatalf("notices = %d after the slot frees", n)
	}
}

func TestMergeVersusClaimRaceNeverLosesOrDoubles(t *testing.T) {
	t.Parallel()
	f := newReqFx(t)
	p := f.pair(true)
	for i := 0; i < 200; i++ {
		f.exec("DELETE FROM relay_requests")
		f.exec("DELETE FROM messages WHERE conversation_id=?", p.ac)
		f.exec("DELETE FROM turns WHERE conversation_id=?", p.ac)
		ra := f.answeredReply(p.a, "b1", "ALPHA reply")
		f.deps.Sweep(f.ctx)
		creator, _ := f.noticeTurn(p.ac)
		if creator == "" {
			t.Fatalf("iter %d: creator missing", i)
		}
		rb := f.answeredReply(p.a, "b2", "BETA reply")
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_ = f.store.Write(f.ctx, func(q db.CoreConn) error {
				_, err := q.ExecContext(f.ctx, "UPDATE turns SET status='in_flight' WHERE id=? AND status='queued'", creator)
				return err
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			f.deps.Sweep(f.ctx)
		}()
		close(start)
		wg.Wait()
		texts := f.str("SELECT COALESCE(GROUP_CONCAT(prompt_text),'') FROM turns WHERE conversation_id=?", p.ac)
		if texts == nil {
			t.Fatalf("iter %d: no notice text", i)
		}
		if n := strings.Count(*texts, "BETA reply"); n > 1 {
			t.Fatalf("iter %d: BETA doubled:\n%s", i, *texts)
		}
		if n := strings.Count(*texts, "ALPHA reply"); n != 1 {
			t.Fatalf("iter %d: ALPHA count = %d", i, n)
		}
		if l := f.link(rb); l != nil {
			cur := f.str("SELECT status FROM turns WHERE id=?", creator)
			if cur == nil || *cur != "queued" {
				t.Fatalf("iter %d: linked but claim won (status %v)", i, cur)
			}
			if !strings.Contains(*texts, "2 筆結果") {
				t.Fatalf("iter %d: linked without merged title:\n%s", i, *texts)
			}
		}
		if l := f.link(ra); l != nil && *l != creator {
			t.Fatalf("iter %d: creator linked elsewhere", i)
		}
	}
}
