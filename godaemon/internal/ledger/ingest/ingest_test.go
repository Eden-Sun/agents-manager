package ingest

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `INSERT INTO projects (id,path,label,created_at,mode) VALUES ('p1','/test/p1','p1','t','expert');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('mgr','p1','mgr','claude','t','t','manager'),('exec','p1','exec','claude','t','t','executor');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('c1','mgr','t');
INSERT INTO turns (id,conversation_id,origin,status,created_at) VALUES ('t1','c1','web','in_flight','t');
INSERT INTO messages (id,conversation_id,role,content,source,created_at) VALUES ('m1','c1','user','hi','web','t');`

type taken struct {
	*Service
	store *db.CoreStore
	on    bool
	sent  []map[string]any
}

func service(t *testing.T) *taken {
	t.Helper()
	s, _ := testdb.ShadowStore(t, seed)
	k := &taken{store: s, on: true}
	in, err := New(Deps{Store: s, AutoIngest: func(context.Context) bool { return k.on }, Emit: func(_ context.Context, kind string, payload map[string]any) {
		k.sent = append(k.sent, map[string]any{"kind": kind, "payload": payload})
	}})
	if err != nil {
		t.Fatal(err)
	}
	k.Service = in
	return k
}

func (k *taken) titles(t *testing.T) (out []string) {
	t.Helper()
	if err := k.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT title||'/'||owner_bot_id||'/'||source_message_id||'/'||source_turn_id FROM ledger_items")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOnlyWhatAPersonTypedIsTakenInFromEitherPath(t *testing.T) {
	who, basis := "exec", "specialist:p1"
	reply := `{"text":"上一句"}`
	for _, c := range []struct {
		name  string
		relay prompt.RelaySrc
		typed bool
	}{
		{"the user", prompt.TrustedRelay(nil), true},
		{"the user quoting a reply", prompt.RelaySrc{QueueClass: ports.QueueClassUser, ReplyJSON: &reply}, true},
		{"keep-warm and expect-run prompts", prompt.DaemonSystemRelay(), false},
		{"a daemon notice", prompt.DaemonNoticeRelay(nil), false},
		{"a daemon notice for a bot", prompt.DaemonNoticeRelay(&who), false},
		{"a reminder queued without a sender", prompt.RelaySrc{QueueClass: ports.QueueClassDaemonNotice}, false},
		{"another bot", prompt.TrustedRelay(&who), false},
		{"another bot in the user lane", prompt.UserRelay(&who), false},
		{"another bot with a basis", prompt.RelaySrc{From: &who, QueueClass: ports.QueueClassRelay, Auth: &basis}, false},
		{"an unverified sender", prompt.RelaySrc{Unverified: true, QueueClass: ports.QueueClassUser}, false},
		{"the relay lane without a sender", prompt.RelaySrc{QueueClass: ports.QueueClassRelay}, false},
	} {
		for path, send := range map[string]func(k *taken){
			"a running bot": func(k *taken) { k.IngestUserPrompt(context.Background(), c.relay, "mgr", "m1", "t1", " 請查 CI ") },
			"a stopped bot": func(k *taken) {
				r := start.Relay{From: c.relay.From, Unverified: c.relay.Unverified, Daemon: c.relay.Daemon, QueueClass: c.relay.QueueClass, Auth: c.relay.Auth, ReplyJSON: c.relay.ReplyJSON}
				k.IngestStartPrompt(context.Background(), r, "mgr", "m1", "t1", " 請查 CI ")
			},
		} {
			k := service(t)
			send(k)
			send(k)
			got := k.titles(t)
			if !c.typed {
				if len(got) != 0 || len(k.sent) != 0 {
					t.Errorf("%s to %s: %v %v", c.name, path, got, k.sent)
				}
				continue
			}
			if !reflect.DeepEqual(got, []string{"請查 CI/mgr/m1/t1"}) || len(k.sent) != 1 {
				t.Errorf("%s to %s: one message, one item, one event: %v %v", c.name, path, got, k.sent)
			}
		}
	}
}

func TestIngestAnnouncesTheItemItMadeAndNothingElse(t *testing.T) {
	ctx, user := context.Background(), prompt.TrustedRelay(nil)
	k := service(t)
	k.on = false
	k.IngestUserPrompt(ctx, user, "mgr", "m1", "t1", "x")
	k.IngestStartPrompt(ctx, start.Relay{QueueClass: ports.QueueClassUser}, "mgr", "m1", "t1", "x")
	k.on = true
	k.IngestUserPrompt(ctx, user, "exec", "m1", "t1", "x")
	k.IngestUserPrompt(ctx, user, "mgr", "no-such-message", "t1", "x")
	if got := k.titles(t); len(got) != 0 || len(k.sent) != 0 {
		t.Fatal(got, k.sent)
	}
	k.IngestUserPrompt(ctx, user, "mgr", "m1", "t1", "x")
	if len(k.sent) != 1 || k.sent[0]["kind"] != "ledger_updated" {
		t.Fatal(k.sent)
	}
	payload := k.sent[0]["payload"].(map[string]any)
	if m := payload["source_message_id"].(*string); payload["project_id"] != "p1" || *m != "m1" || payload["item_id"] == "" || len(payload) != 3 {
		t.Fatal(payload)
	}
}

func TestIngestNeedsEveryPart(t *testing.T) {
	s, _ := testdb.ShadowStore(t, seed)
	full := Deps{Store: s, AutoIngest: func(context.Context) bool { return true }, Emit: func(context.Context, string, map[string]any) {}}
	for i, cut := range []func(*Deps){func(d *Deps) { d.Store = nil }, func(d *Deps) { d.AutoIngest = nil }, func(d *Deps) { d.Emit = nil }} {
		d := full
		cut(&d)
		if in, err := New(d); err == nil || in != nil {
			t.Errorf("%d: %v", i, err)
		}
	}
}
