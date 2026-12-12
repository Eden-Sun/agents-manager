package reconcile

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (re *runnerEnv) setConnected(host string, on bool) {
	re.hosts.mu.Lock()
	re.hosts.connected[host] = on
	re.hosts.mu.Unlock()
}

func (re *runnerEnv) runCount(bot string) int64 {
	re.t.Helper()
	return re.scalar("SELECT COUNT(*) FROM runs WHERE bot_id=?", bot).(int64)
}

func (re *runnerEnv) unreadableRun(bot string) string {
	re.t.Helper()
	id := db.NewULID()
	re.exec("INSERT INTO runs (id,bot_id,state,agent_status,adopted,started_at) VALUES (?,?,'running','idle','unreadable','2020-01-01T00:00:00.000Z')", id, bot)
	return id
}

func (re *runnerEnv) endRun(run string) {
	re.t.Helper()
	re.exec("UPDATE runs SET adopted=0, state='exited', ended_at=? WHERE id=?", db.Now(), run)
}

func TestAutostartRunsOncePerHostAndOnlyAfterASuccessfulReconcile(t *testing.T) {
	re := newRunnerEnv(t)
	ctx := context.Background()
	if re.r.AutostartAfterReconcile(ctx, "far", false) {
		t.Fatal("對帳失敗不跑")
	}
	if !re.r.AutostartAfterReconcile(ctx, "far", true) {
		t.Fatal("失敗那次不算數：下次連上照跑")
	}
	if re.r.AutostartAfterReconcile(ctx, "far", true) {
		t.Fatal("重連不再跑")
	}
	if !re.r.AutostartAfterReconcile(ctx, "local", true) {
		t.Fatal("每台主機各算各的")
	}
}

func TestAutostartRetriesBotsSkippedWhileTheHostIsDisconnected(t *testing.T) {
	re := newRunnerEnv(t)
	first, second := re.autostartBot("first", "claude"), re.autostartBot("second", "claude")
	re.setConnected("local", false)
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) || re.activeRunID(first) != "" || re.activeRunID(second) != "" {
		t.Fatal("a disconnected host starts nothing")
	}
	re.setConnected("local", true)
	eventually(t, "重連後補起兩顆", func() bool { return re.activeRunID(first) != "" && re.activeRunID(second) != "" })
	eventually(t, "the pass completes", func() bool { return re.r.AutostartStatus("local") == AutostartDone })
	if re.runCount(first) != 1 || re.runCount(second) != 1 {
		t.Fatal("每顆只起一次")
	}
}

func TestDroppingAnInterruptedAutostartClaimAllowsALaterPass(t *testing.T) {
	re := newRunnerEnv(t)
	claim, ok := re.r.beginClaim("local")
	if !ok || re.r.AutostartStatus("local") != AutostartInProgress {
		t.Fatal("claim absent host")
	}
	since := claim.since
	claim.drop()
	if re.r.AutostartStatus("local") != AutostartNotRun {
		t.Fatal("cancelled pass clears its claim")
	}
	retry, ok := re.r.beginClaim("local")
	if !ok || retry.since != since {
		t.Fatal("retry preserves the first attempt time")
	}
	retry.complete()
	retry.drop()
	re.r.mu.Lock()
	_, kept := re.r.since["local"]
	re.r.mu.Unlock()
	if re.r.AutostartStatus("local") != AutostartDone || kept {
		t.Fatal("completed pass releases its retry time and stays done")
	}
	if _, ok := re.r.beginClaim("local"); ok {
		t.Fatal("completed pass runs once")
	}
}

func TestAnAutostartThatCannotListBotsStartsThemOnceTheDBCan(t *testing.T) {
	re := newRunnerEnv(t)
	bot := re.autostartBot("auto", "claude")
	ctx := context.Background()
	re.hide("bots")
	ran := re.r.AutostartAfterReconcile(ctx, "local", true)
	re.unhide("bots")
	if !ran {
		t.Fatal("the host still counts as run")
	}
	eventually(t, "DB 恢復之後，沒有任何重連也要起來", func() bool { return re.activeRunID(bot) != "" })
	if re.r.AutostartAfterReconcile(ctx, "local", true) || re.runCount(bot) != 1 {
		t.Fatal("主機照樣只算跑過一次，只起一次")
	}
}

func TestAnAutostartThatCannotReadActiveRunsRetriesThatBot(t *testing.T) {
	re := newRunnerEnv(t)
	bot := re.autostartBot("auto", "claude")
	run := re.unreadableRun(bot)
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) {
		t.Fatal("ran")
	}
	time.Sleep(50 * time.Millisecond)
	if re.runCount(bot) != 1 {
		t.Fatal("讀不到它在不在跑：不起")
	}
	re.endRun(run)
	eventually(t, "讀得到之後再判斷：確定沒在跑就起", func() bool { return re.activeRunID(bot) != "" })
}

func TestAnAutostartBotThatCannotBeJudgedIsSkippedAndRetriedAlone(t *testing.T) {
	re := newRunnerEnv(t)
	good, later, stopped := re.autostartBot("good", "claude"), re.autostartBot("later", "claude"), re.autostartBot("stopped", "claude")
	laterRun, stoppedRun := re.unreadableRun(later), re.unreadableRun(stopped)
	if !re.r.AutostartAfterReconcile(context.Background(), "local", true) {
		t.Fatal("ran")
	}
	if re.activeRunID(good) == "" || re.runCount(later) != 1 || re.runCount(stopped) != 1 {
		t.Fatal("讀得到的照起，判斷不了的不起")
	}
	re.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at,ended_at) VALUES (?,?,'stopped','idle',?,?)", db.NewULID(), stopped, db.Now(), db.Now())
	re.endRun(stoppedRun)
	re.endRun(laterRun)
	eventually(t, "讀得到之後補起", func() bool { return re.activeRunID(later) != "" })
	eventually(t, "the pass completes", func() bool { return re.r.AutostartStatus("local") == AutostartDone })
	if re.activeRunID(stopped) != "" || re.runCount(stopped) != 2 {
		t.Fatal("使用者停掉的不再替它起")
	}
	if re.runCount(good) != 1 {
		t.Fatal("已經判斷過的不再碰")
	}
}
