package stateview

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func seedUnread(e *env) {
	now := "2026-09-15T00:00:00.000Z"
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('b','p','b','claude','t',?)", now)
	e.exec("INSERT INTO conversations (id,bot_id,created_at) VALUES ('c','b',?)", now)
	for _, tc := range [][2]string{{"t1", "2026-09-15T01:00:00.000Z"}, {"t2", "2026-09-15T02:00:00.000Z"}, {"t3", "2026-09-15T03:00:00.000Z"}} {
		e.exec("INSERT INTO turns (id,conversation_id,origin,status,created_at,completed_at) VALUES (?,'c','web','completed',?,?)", tc[0], tc[1], tc[1])
		e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,'c',?,'user','q','web',?)", "u-"+tc[0], tc[0], tc[1])
		for k := 0; k < 2; k++ {
			e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,'c',?,'assistant','a','hook',?)", fmt.Sprintf("a%d-%s", k, tc[0]), tc[0], tc[1])
		}
	}
}

func (e *env) unread() (int64, bool) {
	e.t.Helper()
	var m map[string]int64
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		m, err = UnreadCounts(e.ctx, q)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	n, ok := m["b"]
	return n, ok
}

func TestTheUnreadQuerySeeksMessagesByConversationAndTimeInsteadOfScanningThem(t *testing.T) {
	e := newEnv(t)
	var details []string
	if err := e.store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(e.ctx, "EXPLAIN QUERY PLAN "+unreadSQL)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var a, b, c int64
			var d string
			if err := r.Scan(&a, &b, &c, &d); err != nil {
				return err
			}
			details = append(details, d)
		}
		return r.Err()
	}); err != nil {
		t.Fatal(err)
	}
	seek := false
	for _, d := range details {
		if strings.HasPrefix(d, "SEARCH m USING COVERING INDEX messages_assistant_unread (conversation_id=? AND created_at>") {
			seek = true
		}
		if strings.HasPrefix(d, "SCAN m") {
			t.Fatalf("must not scan messages: %v", details)
		}
	}
	if !seek {
		t.Fatalf("must range-seek messages: %v", details)
	}
}

func TestASoftDeletedBotIsLeftOutOfTheUnreadCounts(t *testing.T) {
	e := newEnv(t)
	seedUnread(e)
	e.exec("DELETE FROM bot_reads")
	if n, _ := e.unread(); n != 3 {
		t.Fatalf("unread = %d, want 3", n)
	}
	e.exec("UPDATE bots SET deleted_at = '2026-09-16T00:00:00.000Z' WHERE id = 'b'")
	if _, ok := e.unread(); ok {
		t.Fatal("a soft-deleted bot is left out")
	}
}

func TestOneSharedMarkCountsTurnsAfterIt(t *testing.T) {
	e := newEnv(t)
	seedUnread(e)
	e.exec("DELETE FROM bot_reads")
	if n, _ := e.unread(); n != 3 {
		t.Fatalf("no mark = everything unread, deduped by turn: %d", n)
	}
	e.exec("INSERT INTO bot_reads (bot_id, read_at, message_id) VALUES ('b','2026-09-15T02:00:00.000Z','a0-t2')")
	if n, _ := e.unread(); n != 2 {
		t.Fatalf("a1-t2 sorts after the mark and t3 is unread: %d", n)
	}
	e.exec("UPDATE bot_reads SET message_id='a1-t2'")
	if n, _ := e.unread(); n != 1 {
		t.Fatalf("only t3 is left: %d", n)
	}
	e.exec("UPDATE bot_reads SET read_at='2026-09-15T03:00:01.000Z', message_id=''")
	if _, ok := e.unread(); ok {
		t.Fatal("nothing after the mark")
	}
	var marks map[string]ReadMark
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		marks, err = Marks(e.ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := jsonText(t, MarkJSON(marks["b"])); got != `{"at":"2026-09-15T03:00:01.000Z","id":""}` {
		t.Fatalf("a mark whose message is gone has no seq: %s", got)
	}
	e.exec("UPDATE bot_reads SET read_at='2026-09-15T02:00:00.000Z', message_id='a1-t2'")
	if err := e.store.Read(func(q db.CoreConn) error {
		var err error
		marks, err = Marks(e.ctx, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if m := marks["b"]; m.Seq == nil || !strings.HasPrefix(jsonText(t, MarkJSON(m)), `{"at":"2026-09-15T02:00:00.000Z","id":"a1-t2","seq":`) {
		t.Fatalf("a mark on an existing message carries its rowid: %s", jsonText(t, MarkJSON(m)))
	}
}

func TestInAnExpertProjectRelayTurnsAreNotUnreadButAUserSupplementIs(t *testing.T) {
	e := newEnv(t)
	seedUnread(e)
	e.exec("DELETE FROM bot_reads")
	for _, tc := range [][2]string{{"t4", "2026-09-15T04:00:00.000Z"}, {"t5", "2026-09-15T05:00:00.000Z"}} {
		e.exec("INSERT INTO turns (id,conversation_id,origin,status,created_at,completed_at) VALUES (?,'c','web','completed',?,?)", tc[0], tc[1], tc[1])
		e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES (?,'c',?,'user','relay','web','daemon',?)", "r-"+tc[0], tc[0], tc[1])
		e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES (?,'c',?,'assistant','a','hook',?)", "a0-"+tc[0], tc[0], tc[1])
	}
	e.exec("INSERT INTO messages (id,conversation_id,turn_id,role,content,source,created_at) VALUES ('s-t5','c','t5','user','補話','web','2026-09-15T05:00:00.000Z')")
	if n, _ := e.unread(); n != 5 {
		t.Fatalf("plain project = %d", n)
	}
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	if n, _ := e.unread(); n != 4 {
		t.Fatalf("expert project = %d", n)
	}
	e.exec("UPDATE bots SET role='manager' WHERE id='b'")
	if n, _ := e.unread(); n != 5 {
		t.Fatalf("expert manager = %d", n)
	}
}
