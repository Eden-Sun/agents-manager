package bgjobsobs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const twoShells = "  ⏵⏵ accept edits on · 2 shells · ↓ to manage\n"

func fixture() (Deps, *[]string, *uint32) {
	var emitted []string
	svc := uint32(0)
	d := Deps{
		Counts:        lcaux.NewBackgroundCounts(portstest.NewFakeClock(0)),
		Services:      func(context.Context, db.Run, string) uint32 { return svc },
		EmitBotStatus: func(_ context.Context, b string) { emitted = append(emitted, b) },
	}
	return d, &emitted, &svc
}

func TestObserveRecordsAndEmitsOnlyWhenTheCountChanges(t *testing.T) {
	d, emitted, _ := fixture()
	run := db.Run{ID: "r", BotID: "b"}
	n := lcaux.ParseBackgroundJobs("claude", twoShells)
	if n == 0 {
		t.Fatal("fixture 行與 Go 解析不符")
	}
	d.Observe(context.Background(), run, "claude", twoShells, "p")
	if got, ok := d.Counts.Known("r"); !ok || got != n || len(*emitted) != 1 {
		t.Fatalf("known %d %v emitted %v", got, ok, *emitted)
	}
	d.Observe(context.Background(), run, "claude", twoShells, "p")
	if len(*emitted) != 1 {
		t.Fatal("數字沒變不推 bot_status")
	}
}

func TestClaudeSubtractsResidentServicesAndHookReconcileWins(t *testing.T) {
	d, _, svc := fixture()
	run := db.Run{ID: "r", BotID: "b"}
	n := lcaux.ParseBackgroundJobs("claude", twoShells)
	if n == 0 {
		t.Fatal("fixture 行與 Go 解析不符")
	}
	*svc = n + 5
	d.Observe(context.Background(), run, "claude", twoShells, "p")
	if got, _ := d.Counts.Known("r"); got != 0 {
		t.Fatalf("常駐服務扣到 0 為止（saturating）：%d", got)
	}
	d.Reconcile = func(string, uint32) uint32 { return 7 }
	d.Observe(context.Background(), run, "claude", twoShells, "p")
	if got, _ := d.Counts.Known("r"); got != 7 {
		t.Fatalf("hook 帳在寬限內以 hook 為準：%d", got)
	}
	d.Observe(context.Background(), db.Run{ID: "x", BotID: "b"}, "codex", "", "p")
	if got, _ := d.Counts.Known("x"); got != 0 {
		t.Fatal("codex 不走 claude 的扣除與 reconcile")
	}
}

func TestRefreshOnlyReadsRunningSupportedKindsWithAPane(t *testing.T) {
	d, _, _ := fixture()
	pane := "p"
	reads := 0
	read := func(_ context.Context, _ db.Run, lines uint32) (string, bool) {
		reads++
		if lines != 80 {
			t.Fatal("讀 visible 80 行")
		}
		return "", true
	}
	ctx := context.Background()
	for _, c := range []struct {
		run  db.Run
		kind string
		want bool
	}{
		{db.Run{ID: "a", State: "running", PaneID: &pane}, "claude", true},
		{db.Run{ID: "b", State: "running", PaneID: &pane}, "grok", false},
		{db.Run{ID: "c", State: "starting", PaneID: &pane}, "codex", false},
		{db.Run{ID: "d", State: "running"}, "agy", false},
	} {
		if got := d.Refresh(ctx, c.run, c.kind, read); got != c.want {
			t.Fatalf("%s %s => %v", c.run.ID, c.kind, got)
		}
	}
	if reads != 1 {
		t.Fatalf("reads %d", reads)
	}
	if _, ok := d.Counts.Known("a"); !ok {
		t.Fatal("讀到就記帳")
	}
}

func TestOnlyClaudeSubtractsResidentServices(t *testing.T) {
	d, _, svc := fixture()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "crates", "am-lifecycle", "src", "lifecycle", "fixtures", "codex-0.157-background-working-bg.txt"))
	if err != nil {
		t.Fatal(err)
	}
	n := lcaux.ParseBackgroundJobs("codex", string(raw))
	if n == 0 {
		t.Fatal("fixture 要有背景工作")
	}
	*svc = n
	d.Observe(context.Background(), db.Run{ID: "x", BotID: "b"}, "codex", string(raw), "p")
	if got, _ := d.Counts.Known("x"); got != n {
		t.Fatalf("codex 不扣常駐服務：%d want %d", got, n)
	}
}

func TestARefreshThatCannotReadKeepsTheOldCount(t *testing.T) {
	d, _, _ := fixture()
	pane := "p"
	d.Counts.Record("a", 2)
	ok := d.Refresh(context.Background(), db.Run{ID: "a", State: "running", PaneID: &pane}, "claude", func(context.Context, db.Run, uint32) (string, bool) { return "", false })
	if got, _ := d.Counts.Known("a"); ok || got != 2 {
		t.Fatalf("讀不到就回 false、不改舊帳：%v %d", ok, got)
	}
}

func TestReconcileTakesTheRunIDAndTheStatusEventTheBotID(t *testing.T) {
	d, emitted, svc := fixture()
	*svc = 1
	var reconciled []string
	d.Reconcile = func(runID string, n uint32) uint32 { reconciled = append(reconciled, runID); return n }
	d.Observe(context.Background(), db.Run{ID: "run-A", BotID: "bot-B"}, "claude", twoShells, "p")
	if len(reconciled) != 1 || reconciled[0] != "run-A" || len(*emitted) != 1 || (*emitted)[0] != "bot-B" {
		t.Fatalf("以 run 對帳、以 bot 推狀態：%v %v", reconciled, *emitted)
	}
	if got, _ := d.Counts.Known("run-A"); got != 1 {
		t.Fatalf("兩個背景工作扣一個服務記 1：%d", got)
	}
}
