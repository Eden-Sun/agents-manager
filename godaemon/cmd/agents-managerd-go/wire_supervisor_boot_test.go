package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func bootPtr(s string) *string { return &s }

func bootStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestAFailedClearOfTheOldSleepMarkerIsReturnedToTheBoot(t *testing.T) {
	ctx := context.Background()
	c := shadowCore(t, nil)
	if err := c.supBoot.retireSleepMarkers(ctx); err != nil {
		t.Fatalf("前提：表還在時清舊標記要成功：%v", err)
	}
	if err := c.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.supBoot.retireSleepMarkers(ctx); err == nil {
		t.Fatal("清舊睡眠標記失敗要回錯給啟動流程，不能吞掉")
	}
}

func TestTheResponderFoldsIntoTheManagerProjectOnlyOnce(t *testing.T) {
	ctx := context.Background()
	c := shadowCore(t, nil)
	agmDir := filepath.Join(t.TempDir(), "agm")
	respDir := responder.Dir(c.shadowRoot)
	for _, d := range []string{agmDir, respDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	setup := supervisorSetup(c)
	if err := setup.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		agmBot := config.NewBot("AGM", "claude")
		agmBot.ID = bootPtr("b-agm")
		agmProj := config.NewProject(agmDir, "AGM")
		agmProj.ID = bootPtr("p-agm")
		agmProj.Bots = []config.BotCfg{agmBot}
		respBot := config.NewBot(responder.BotName, "claude")
		respBot.ID = bootPtr("b-resp")
		respProj := config.NewProject(respDir, responder.BotName)
		respProj.ID = bootPtr("p-resp")
		respProj.Bots = []config.BotCfg{respBot}
		cfg.Projects = []config.ProjectCfg{agmProj, respProj}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetOrInit(ctx, c.store); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnv(ctx, c.store, "b-agm", "p-agm", agmDir); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRoleEnv(ctx, c.store, store.RoleResponder, "b-resp", "p-resp", respDir); err != nil {
		t.Fatal(err)
	}

	if err := c.supBoot.mergeResponder(ctx); err != nil {
		t.Fatalf("併回巡檢專案：%v", err)
	}
	folded, err := setup.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(folded.Projects) != 1 || bootStr(folded.Projects[0].ID) != "p-agm" {
		t.Fatalf("空掉的舊專案要不見、協調者併進 p-agm：%+v", folded.Projects)
	}
	if n := len(folded.Projects[0].Bots); n != 2 {
		t.Fatalf("p-agm 應有 2 顆 bot，實際 %d", n)
	}
	row, err := store.GetRole(ctx, c.store, store.RoleResponder)
	if err != nil {
		t.Fatal(err)
	}
	if bootStr(row.ProjectID) != "p-agm" || bootStr(row.Cwd) != respDir {
		t.Fatalf("角色表：專案要換成 p-agm、工作目錄不跟著搬：project=%v cwd=%v", row.ProjectID, row.Cwd)
	}

	userBot := config.NewBot("user-bot", "claude")
	userBot.ID = bootPtr("b-user")
	if err := setup.Config.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			if bootStr(cfg.Projects[i].ID) == "p-agm" {
				cfg.Projects[i].Bots = append(cfg.Projects[i].Bots, userBot)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := setup.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.supBoot.mergeResponder(ctx); err != nil {
		t.Fatalf("第二次啟動：%v", err)
	}
	again, err := setup.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Projects, before.Projects) {
		t.Fatalf("第二次併回不該再把協調者挪位（使用者後來加的 bot 之後不能被換位）：\n before=%+v\n after=%+v", before.Projects, again.Projects)
	}
}

func TestTheShadowDeployActionsNeverReachTheLiveActions(t *testing.T) {
	ctx := context.Background()
	c := shadowCore(t, nil)
	if _, live := c.outbound.deployActions.(deploynow.LiveActions); live {
		t.Fatal("影子模式不能接上 LiveActions")
	}
	a := shadowDeployActions{deny: c.deny}
	dir := t.TempDir()
	req := filepath.Join(dir, "req.json")
	if err := os.WriteFile(req, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(dir, "new.json")
	before := c.deny.calls.Load()
	errs := map[string]error{
		"kick":          a.Kick(ctx),
		"fetch main":    a.FetchMain(ctx, dir),
		"write request": a.WriteRequest(ctx, created, []byte("x")),
		"remove":        a.RemoveRequest(ctx, req),
	}
	for name, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "shadow") {
			t.Fatalf("%s 在影子模式要一律拒絕：%v", name, err)
		}
	}
	if got := c.deny.calls.Load() - before; got != 4 {
		t.Fatalf("拒絕次數 = %d，want 4", got)
	}
	if _, err := os.Stat(created); err == nil {
		t.Fatal("影子模式不能寫請求檔")
	}
	if raw, err := os.ReadFile(req); err != nil || string(raw) != "keep" {
		t.Fatalf("影子模式不能刪請求檔：%q %v", raw, err)
	}
}
