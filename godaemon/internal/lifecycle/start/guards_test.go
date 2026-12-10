package start

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAForkStagesItsOwnSourceTranscriptEvenWhenAnotherBotHasTheSameSession(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	const sid = "6f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
	run := func(bot ports.BotID, started, transcript string) {
		e.exec("INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES (?,?,'stopped','idle',?,?,?,?)", db.NewULID(), bot, sid, transcript, started, started)
	}
	earlier := e.bot("other-earlier", "claude")
	source := e.bot("fork-src", "claude")
	later := e.bot("other-later", "claude")
	run(earlier.ID, "2026-08-01T00:00:00Z", "/home/u/.claude/projects/-other-early/"+sid+".jsonl")
	run(source.ID, "2026-09-01T00:00:00Z", "/home/u/.claude/projects/-work-p/"+sid+".jsonl")
	run(later.ID, "2026-10-01T00:00:00Z", "/home/u/.claude/projects/-other-late/"+sid+".jsonl")
	fresh := e.bot("fork-new", "claude")
	e.forkFrom[fresh.ID] = source.ID
	if _, err := e.svc.StartBotWith(ctx, fresh.ID, ports.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.rw.staged, []string{"/home/u/.claude/projects/-work-p/" + sid + ".jsonl"}) {
		t.Fatalf("只複製來源 bot 自己的紀錄檔，不 fork 到別人的 session：%v", e.rw.staged)
	}
}

func TestWithdrawTurnWaitsForTheBotLock(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	bot := e.bot("withdraw-lock", "claude")
	turn := waitingTurn(e, bot, "crid-lock")
	guard, err := e.svc.d.Locks.LockBot(ctx, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	var held atomic.Bool
	held.Store(true)
	revokedWhileHeld := make(chan bool, 1)
	e.rw.revoke = func(ports.TurnID) (bool, error) {
		revokedWhileHeld <- held.Load()
		return true, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.WithdrawTurn(ctx, turn)
		done <- err
	}()
	select {
	case whileHeld := <-revokedWhileHeld:
		if whileHeld {
			guard.Unlock()
			t.Fatal("持鎖時撤回不能先跑")
		}
	case <-time.After(2 * time.Second):
	}
	held.Store(false)
	guard.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAWithdrawalThatLosesTheRevokeIsAConflict(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("withdraw-lost", "claude")
	turn := waitingTurn(e, bot, "crid-lost")
	e.rw.revoke = func(ports.TurnID) (bool, error) { return false, nil }
	if _, err := e.svc.WithdrawTurn(context.Background(), turn); !isConflict(err) {
		t.Fatalf("沒撤成要回 409，不能當成功：%v", err)
	}
}

func TestOnlyAQueuedTurnIsEverHandedToTheRevoke(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("withdraw-status", "claude")
	turn := waitingTurn(e, bot, "crid-status")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'running','idle',?)", bot.ID, db.Now())
	e.exec("UPDATE turns SET status='in_flight', run_id='r1' WHERE id=?", turn)
	called := false
	e.rw.revoke = func(ports.TurnID) (bool, error) { called = true; return true, nil }
	if _, err := e.svc.WithdrawTurn(context.Background(), turn); !isConflict(err) || called {
		t.Fatalf("不是 queued 就不撤：err=%v revoke=%v", err, called)
	}
}

func TestFlushIfRunningKeepsWaitingWhenTheRunCannotBeRead(t *testing.T) {
	e := newEnv(t, "")
	bot := e.bot("flush-err", "claude")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r1',?,'running','idle',?)", bot.ID, db.Now())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e.svc.FlushIfRunning(ctx, bot.ID, "r1") {
		t.Fatal("查詢出錯：繼續等，不當成結束")
	}
	if len(e.flushed) != 0 {
		t.Fatal(e.flushed)
	}
}
