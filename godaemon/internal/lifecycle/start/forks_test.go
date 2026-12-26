package start

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func codexWithSession(e *env, name, sid string) db.Bot {
	b := e.bot(name, "codex")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES (?,?,'stopped','idle',?,'2026-09-01T00:00:00Z','2026-09-01T00:01:00Z')", db.NewULID(), b.ID, sid)
	return b
}

func TestNoPendingForkWithoutAConfigSourceOrASourceSession(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := codexWithSession(e, "fork-none", "sid-x")
	if got, err := e.svc.PendingFork(ctx, bot); err != nil || got != nil {
		t.Fatal("沒有 fork_from", got, err)
	}
	noSession := codexWithSession(e, "fork-empty-src", "sid-tmp")
	e.exec("DELETE FROM runs WHERE bot_id = ?", noSession.ID)
	fresh := e.bot("fork-new2", "claude")
	e.forkFrom[fresh.ID] = noSession.ID
	if got, err := e.svc.PendingFork(ctx, fresh); err != nil || got != nil {
		t.Fatal("來源沒有 session：不分岔", got, err)
	}
}

func TestPendingForkUntilTheForkHasItsOwnSession(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	source := codexWithSession(e, "fork-src", "sid-src")
	fresh := e.bot("fork-new", "codex")
	e.forkFrom[fresh.ID] = source.ID
	got, err := e.svc.PendingFork(ctx, fresh)
	if err != nil || got == nil || got.SessionID != "sid-src" || got.SourceBot != source.ID {
		t.Fatal(got, err)
	}
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES (?,?,'stopped','idle','sid-own','2026-09-01T00:00:00Z','2026-09-01T00:02:00Z')", db.NewULID(), fresh.ID)
	if got, err := e.svc.PendingFork(ctx, fresh); err != nil || got != nil {
		t.Fatal("有自己的 session 就不再 fork 來源", got, err)
	}
}

func TestForkIdentityNoteUsesSourceAndItsChildrenOnly(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	src, target, child := e.bot("old-bot", "claude"), e.bot("new-bot", "claude"), e.bot("old-child", "claude")
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", src.ID, child.ID)
	for _, c := range [][2]string{{src.ID, "old-agent"}, {child.ID, "old-agent-child"}} {
		e.exec("INSERT INTO runs (id,bot_id,state,agent_status,agent_name,started_at) VALUES (?,?,'stopped','idle',?,?)", db.NewULID(), c[0], c[1], db.Now())
	}
	e.exec("INSERT INTO fork_ops (client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, created_at, updated_at) VALUES (?,?,'',?,'old-session',?,'started',?,?)",
		db.NewULID(), src.ID, target.ID, target.Name, db.Now(), db.Now())
	note, err := e.svc.forkIdentityNote(ctx, target.ID)
	if err != nil || note == nil {
		t.Fatal(note, err)
	}
	for _, text := range []string{"old-bot", "old-agent", "old-agent-child", "$AM_AGENT_NAME", "herdr agent list"} {
		if !strings.Contains(*note, text) {
			t.Fatalf("%q missing %q", *note, text)
		}
	}
	for _, id := range []string{src.ID, child.ID} {
		if n, err := e.svc.forkIdentityNote(ctx, id); err != nil || n != nil {
			t.Fatal(id, n, err)
		}
	}
}

func TestForkIdentityNoteFallsBackToTheConfiguredAgentNameAndSaysThereAreNoChildren(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	src, target := e.bot("src", "codex"), e.bot("dst", "codex")
	e.exec("INSERT INTO fork_ops (client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, created_at, updated_at) VALUES (?,?,'',?,'s',?,'created',?,?)",
		db.NewULID(), src.ID, target.ID, target.Name, db.Now(), db.Now())
	note, err := e.svc.forkIdentityNote(ctx, target.ID)
	if err != nil || note == nil || !strings.Contains(*note, "（agent 名 "+e.AgentName("proj", src.ID)+"）") || !strings.Contains(*note, "（目前沒有已知 child）") {
		t.Fatal(note, err)
	}
}

func TestForkIdentityNoteAlsoCoversAHiredForkThatHasNoForkOp(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	src, target := e.bot("lead", "claude"), e.bot("hired", "claude")
	e.forkFrom[target.ID] = src.ID
	note, err := e.svc.forkIdentityNote(ctx, target.ID)
	if err != nil || note == nil {
		t.Fatal(note, err)
	}
	for _, text := range []string{"從 lead（", "$AM_AGENT_NAME", "沒做完", "不要接著做"} {
		if !strings.Contains(*note, text) {
			t.Fatalf("%q missing %q", *note, text)
		}
	}
	e.forkFrom[target.ID] = "gone"
	if note, err := e.svc.forkIdentityNote(ctx, target.ID); err != nil || note != nil {
		t.Fatal(note, err)
	}
}

func TestUnsettledForkOnlyWhileNoGenerationHasASession(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	src, target := e.bot("src", "claude"), e.bot("dst", "claude")
	e.exec("INSERT INTO fork_ops (client_request_id, source_bot_id, requested_name, target_bot_id, session_id, name, state, created_at, updated_at) VALUES (?,?,'',?,'from-src',?,'started',?,?)",
		db.NewULID(), src.ID, target.ID, target.Name, db.Now(), db.Now())
	got := e.svc.unsettledFork(ctx, target.ID)
	if got == nil || got.SessionID != "from-src" || got.SourceBot != src.ID {
		t.Fatal(got)
	}
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at) VALUES (?,?,'running','idle','own',?)", db.NewULID(), target.ID, db.Now())
	if got := e.svc.unsettledFork(ctx, target.ID); got != nil {
		t.Fatal(got)
	}
}

func TestFirstContactUntilTheBotHasSaidSomethingOrBeenSpokenTo(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("first", "claude")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'starting','unknown',?)", bot.ID, db.Now())
	first, err := e.svc.isFirstContact(ctx, bot, "r1")
	if err != nil || !first {
		t.Fatal(first, err)
	}
	e.exec("INSERT INTO messages (id, conversation_id, role, content, source, created_at) VALUES (?,?,'user','hi','web',?)", db.NewULID(), e.conv(bot.ID), db.Now())
	if first, err := e.svc.isFirstContact(ctx, bot, "r1"); err != nil || first {
		t.Fatal(first, err)
	}
}
