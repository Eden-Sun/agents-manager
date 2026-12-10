package projection

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestAMutationTheProjectionWouldRejectLeavesTheFileAndTheDBUntouched(t *testing.T) {
	e := newEnv(t)
	e.write("[server]\nlisten = '127.0.0.1:7788'\n\n[[identities]]\nname = 'work'\nkind = 'claude'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n\n[[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = 'claude'\nidentity = 'work'\n")
	store := e.load()
	if err := e.project(store); err != nil {
		t.Fatal(err)
	}
	beforeText, beforeCfg := e.text(), mustGet(t, store)
	beforeBots := flat(e.rows("SELECT id, kind FROM bots ORDER BY rowid"))
	if beforeBots != "b1|claude" {
		t.Fatalf("投影過了，DB 有那顆 bot：%s", beforeBots)
	}
	cases := map[string]func(*config.Config){
		"unknown identity": func(c *config.Config) { c.Projects[0].Bots[0].Identity = sp("nobody") },
		"kind mismatch":    func(c *config.Config) { c.Projects[0].Bots[0].Kind = "codex" },
		"invalid bot name": func(c *config.Config) { c.Projects[0].Bots[0].Name = "not@valid" },
	}
	for what, mutate := range cases {
		for _, viaProjection := range []bool{false, true} {
			edit := func(c *config.Config) error { mutate(c); return nil }
			var err error
			if viaProjection {
				err = e.svc(store).UpdateAndProject(bg, edit)
			} else {
				err = store.Update(bg, edit)
			}
			wantErr(t, err, "config.toml 未變更")
			if e.text() != beforeText {
				t.Fatalf("%s: 檔案被動過了", what)
			}
			if got := mustGet(t, store); !sameConfig(got, beforeCfg) {
				t.Fatalf("%s: 記憶體裡那份也不能變", what)
			}
		}
	}
	if got := flat(e.rows("SELECT id, kind FROM bots ORDER BY rowid")); got != beforeBots {
		t.Fatalf("DB 不該被動到：%s", got)
	}
	if err := store.Update(bg, func(c *config.Config) error { c.Projects[0].Label = "renamed"; return nil }); err != nil {
		t.Fatalf("合法的改動要過：%v", err)
	}
	if !strings.Contains(e.text(), "renamed") {
		t.Fatal("合法的改動要真的落盤")
	}
}

func TestAHostNamedLocalRefusesToProjectInsteadOfHijackingTheLocalHost(t *testing.T) {
	for text, want := range map[string]string{
		"[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'local'\nssh = 'me@10.0.0.2'\n":               "reserved",
		"[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'mac_builder'\nssh = '-oProxyCommand=true'\n": "ssh target",
	} {
		e := newEnv(t)
		wantErr(t, e.projectText(text), want)
		if e.text() != text {
			t.Fatal("拒絕時檔案一個字都不能動")
		}
	}
}

func TestHostSSHAndSessionAreTrimmedBackIntoTheFile(t *testing.T) {
	e := newEnv(t)
	e.write("[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'mac_builder'\nssh = '  me@10.0.0.2  '\nherdr_session = '  '\n")
	store := e.load()
	if err := e.project(store); err != nil {
		t.Fatalf("空白不該擋開機：%v", err)
	}
	cfg := mustGet(t, store)
	if cfg.Hosts[0].SSH != "me@10.0.0.2" || cfg.Hosts[0].HerdrSession != config.DefaultHerdrSession {
		t.Fatalf("%+v", cfg.Hosts[0])
	}
	if !strings.Contains(e.text(), "ssh = \"me@10.0.0.2\"") {
		t.Fatalf("要真的寫回檔案：%s", e.text())
	}
}

func TestProjectionCanonicalizesRetiredConfigModelsButPreservesExplicitVersions(t *testing.T) {
	e := newEnv(t)
	text := "[server]\nlisten='127.0.0.1:7788'\n[[projects]]\nid='p1'\npath='/tmp'\nlabel='p'\nhost='remote'\n[[projects.bots]]\nid='c'\nname='c'\nkind='codex'\nmodel='gpt-5.6-luna'\n[[projects.bots]]\nid='a'\nname='a'\nkind='claude'\nmodel='claude-opus-4-1'\n[[projects.bots]]\nid='blank'\nname='blank'\nkind='claude'\nmodel='  '\neffort='nonsense'\npersona=' '\ntrack=' ui '\n"
	if err := e.projectText(text); err != nil {
		t.Fatal(err)
	}
	if got := flat(e.rows("SELECT id, model, effort, persona, track FROM bots ORDER BY id")); got != "a|claude-opus-4-1|<nil>|<nil>|<nil>,blank|<nil>|<nil>|<nil>|ui,c|gpt-6-luna|<nil>|<nil>|<nil>" {
		t.Fatal(got)
	}
}

func TestAnIdentityNameIsResolvedOnTheBotsOwnHost(t *testing.T) {
	e := newEnv(t)
	text := func(kind string) string {
		return "[server]\nlisten = '127.0.0.1:7788'\n\n[[identities]]\nname = 'work'\nkind = 'claude'\n\n[[identities]]\nname = 'work'\nkind = 'codex'\nhost = 'mac_builder'\n\n[[projects]]\nid = 'p1'\npath = '/Users/me/wt'\nlabel = 'wt'\nhost = 'mac_builder'\n\n[[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = '" + kind + "'\nidentity = 'work'\n"
	}
	if err := e.projectText(text("codex")); err != nil {
		t.Fatalf("mac_builder 的 work 是 codex，跟 bot 一致：%v", err)
	}
	wantErr(t, e.projectText(text("claude")), "is for codex")
}

func TestBulkOverrideNeverBypassesTheBotCountLimit(t *testing.T) {
	e, _ := seeded(t, "b1", "b2", "b3", "b4")
	wantErr(t, e.projectText(bareServer), "拒絕投影")
	if len(e.liveBots()) != 4 || len(e.liveProjects()) != 1 {
		t.Fatal("拒絕投影時一列都不能動")
	}
	wantErr(t, e.svc(e.load()).ProjectAtStartup(bg, true), "不會放行 bot 刪除")
	if len(e.liveBots()) != 4 || len(e.liveProjects()) != 1 {
		t.Fatal("一列都不能動")
	}
}

func TestOnlyTheExactValue1AllowsABulkDelete(t *testing.T) {
	if !bulkDeleteAllowed("1", true) {
		t.Fatal("1 allows")
	}
	if bulkDeleteAllowed("1", false) || bulkDeleteAllowed("", true) || bulkDeleteAllowed("0", true) || bulkDeleteAllowed("true", true) || bulkDeleteAllowed(" 1", true) || bulkDeleteAllowed("11", true) {
		t.Fatal("only the exact value 1 allows")
	}
	t.Setenv(AllowBulkEnv, "1")
	if !BulkDeleteAllowedByEnv() {
		t.Fatal("env 1 allows")
	}
	t.Setenv(AllowBulkEnv, "yes")
	if BulkDeleteAllowedByEnv() {
		t.Fatal("env yes does not allow")
	}
}

func TestTheBulkAllowanceDoesNotOutliveTheStartupProjection(t *testing.T) {
	e, _ := seeded(t, "b1")
	e.write(bareServer)
	if err := e.svc(e.load()).ProjectAtStartup(bg, true); err != nil {
		t.Fatal(err)
	}
	if len(e.liveBots()) != 0 {
		t.Fatal("the confirmed bulk delete happens once")
	}
	if err := e.projectText(configText("b1")); err != nil {
		t.Fatal(err)
	}
	wantErr(t, e.projectText(bareServer), "拒絕投影", "重啟 daemon")
	if len(e.liveProjects()) != 1 || len(e.liveBots()) != 1 {
		t.Fatal("一列都不能動")
	}
}

func TestAConfigSwappedUnderARunningDaemonIsRefused(t *testing.T) {
	e, store := seeded(t, "b1", "b2", "b3", "b4")
	e.write(bareServer)
	wantErr(t, e.project(store), "拒絕投影")
	if len(e.liveBots()) != 4 {
		t.Fatal("一列都不能動")
	}
	if _, err := e.svc(store).DeleteFromConfig(bg, DeleteBot("b1")); !isNotInConfig(err) {
		t.Fatalf("%v", err)
	}
	if len(e.liveBots()) != 4 {
		t.Fatal("一列都不能動")
	}
}

func TestUpdateAndProjectRefusesABulkRemovalBeforeWriting(t *testing.T) {
	e, store := seeded(t, "b1", "b2", "b3", "b4")
	before := e.text()
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects[0].Bots = c.Projects[0].Bots[:1]
		return nil
	})
	if refusedOf(err) == nil {
		t.Fatalf("%v", err)
	}
	if e.text() != before {
		t.Fatal("TOML 一個字都不能動")
	}
	if len(mustGet(t, store).Projects[0].Bots) != 4 || len(e.liveBots()) != 4 {
		t.Fatal("記憶體與 DB 都不能變")
	}
	if lc := Err(err); lc.HTTPStatus() != 409 || lc.Body["reason"] != "projection_refused" || lc.Body["config_written"] != false || len(lc.Body["bots"].([]string)) != 3 || !strings.Contains(lc.Body["message"].(string), "這次的變更沒有寫進 config.toml") {
		t.Fatalf("%+v", lc.Body)
	}
}

func TestRefusesTwoMissingBotsEvenWhenTheRatioIsBelowThirtyPercent(t *testing.T) {
	all := []string{"b1", "b2", "b3", "b4", "b5", "b6", "b7", "b8", "b9", "b10"}
	e, _ := seeded(t, all...)
	wantErr(t, e.projectText(configText(all[:8]...)), "拒絕投影", "2 顆 bot")
	if len(e.liveBots()) != 10 {
		t.Fatal("一次少兩顆也不可軟刪")
	}
}

func TestRefusesToSoftDeleteASupervisorChildEvenWithStartupBulkOverride(t *testing.T) {
	e, _ := seeded(t, "supervisor", "build")
	e.exec("UPDATE bots SET parent_bot_id = 'supervisor' WHERE id = 'build'")
	e.owned.bots["supervisor"] = true
	e.write(configText("supervisor"))
	wantErr(t, e.svc(e.load()).ProjectAtStartup(bg, true), "supervisor child", "build")
	if len(e.liveBots()) != 2 {
		t.Fatal("明確 bulk override 也不能刪 supervisor child")
	}
}

func TestUpdateAndProjectWritesAndProjectsALegitimateChange(t *testing.T) {
	e, store := seeded(t, "b1", "b2")
	if err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error { c.Projects[0].Label = "renamed"; return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.text(), "renamed") {
		t.Fatal("合法的改動要真的落盤")
	}
	if e.liveProjects()[0].Label != "renamed" {
		t.Fatal("也要真的投影進 DB")
	}
}

func TestARollbackKeepsAnExternalEditMadeBeforeTheFailedProjection(t *testing.T) {
	e, store := seeded(t, "alfa")
	e.insertChild()
	edited := strings.Replace(configText("alfa"), "[server]\nlisten = '127.0.0.1:7788'\n", "[server]\nlisten = '127.0.0.1:7788'\nherdr_session = 'hand-edited'\n", 1)
	edited = strings.Replace(edited, "name = 'alfa'", "name = 'bad@name'", 1)
	e.write(edited)
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		bots := &c.Projects[0].Bots
		(*bots)[0].Name = "alfa"
		bot := (*bots)[0]
		bot.ID, bot.Name = sp("user-review"), "review"
		*bots = append(*bots, bot)
		return nil
	})
	wantErr(t, err, "UNIQUE")
	restored := e.text()
	if !strings.Contains(restored, "hand-edited") {
		t.Fatal("投影失敗的退回不能把使用者的手改蓋掉")
	}
	if !strings.Contains(restored, "bad@name") {
		t.Fatal("rollback 要能還原原本語意不合法的外部設定")
	}
	cfg := mustGet(t, store)
	if cfg.Server.HerdrSession != "hand-edited" || cfg.Projects[0].Bots[0].Name != "bad@name" {
		t.Fatalf("記憶體要回到更新前快照：%+v", cfg.Projects[0].Bots[0])
	}
}

func TestFailedProjectionPreservesAConcurrentExternalAccessDisable(t *testing.T) {
	e, store := seeded(t, "alfa")
	original := mustGet(t, store).Projects[0].Label
	yes, no := true, false
	if err := store.Update(bg, func(c *config.Config) error { c.Server.ExternalAccess = &yes; return nil }); err != nil {
		t.Fatal(err)
	}
	e.insertChild()
	hooked := &hookedStore{Store: store, afterChange: func() {
		if err := store.Update(bg, func(c *config.Config) error {
			c.Server.ExternalAccess = &no
			c.Server.PushSubject = sp("mailto:concurrent@example.test")
			c.Projects[0].Bots[0].Name = "bravo"
			return nil
		}); err != nil {
			t.Errorf("concurrent update: %v", err)
		}
	}}
	err := e.svc(hooked).UpdateAndProject(bg, func(c *config.Config) error {
		c.Server.HerdrSession = "projector"
		c.Projects[0].Label = "after"
		bot := c.Projects[0].Bots[0]
		bot.ID, bot.Name = nil, "review"
		c.Projects[0].Bots = append(c.Projects[0].Bots, bot)
		return nil
	})
	wantErr(t, err, "UNIQUE")
	cfg := mustGet(t, e.load())
	if cfg.Server.ExternalAccess == nil || *cfg.Server.ExternalAccess || cfg.Server.PushSubject == nil || *cfg.Server.PushSubject != "mailto:concurrent@example.test" {
		t.Fatalf("the concurrent disable was lost: %+v", cfg.Server)
	}
	if cfg.Server.HerdrSession == "projector" || len(cfg.Projects[0].Bots) != 1 || cfg.Projects[0].Label != original || cfg.Projects[0].Bots[0].Name != "bravo" {
		t.Fatalf("%+v", cfg.Projects[0])
	}
}

func TestAFailedProjectionDoesNotLeaveEarlierBotsInTheDB(t *testing.T) {
	e, store := seeded(t, "alfa")
	e.insertChild()
	err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		for _, add := range [][2]string{{"user-bravo", "bravo"}, {"user-review", "review"}} {
			bot := c.Projects[0].Bots[0]
			bot.ID, bot.Name = sp(add[0]), add[1]
			c.Projects[0].Bots = append(c.Projects[0].Bots, bot)
		}
		return nil
	})
	wantErr(t, err, "UNIQUE")
	if got := flat(e.rows("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL AND managed_by = 'user' ORDER BY name")); got != "alfa" {
		t.Fatalf("失敗的投影不能在 DB 留下 config 已經退回的 bravo：%s", got)
	}
}

func TestANameCollisionWithAChildRollsTheConfigBack(t *testing.T) {
	e, store := seeded(t, "alfa")
	e.insertChild()
	add := func(id, name string) error {
		return e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
			bot := c.Projects[0].Bots[0]
			bot.ID, bot.Name = sp(id), name
			c.Projects[0].Bots = append(c.Projects[0].Bots, bot)
			return nil
		})
	}
	wantErr(t, add("user-review", "review"), "UNIQUE")
	if bots := mustGet(t, store).Projects[0].Bots; len(bots) != 1 || bots[0].Name != "alfa" {
		t.Fatal("撞名之後 config 不能留下 review")
	}
	if strings.Contains(e.text(), "name = \"review\"") {
		t.Fatal("磁碟上的 TOML 也不能留下 review")
	}
	if got := flat(e.rows("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL ORDER BY name")); got != "alfa,review" {
		t.Fatalf("child 還在，使用者那顆沒寫進 DB：%s", got)
	}
	if err := add("user-bravo", "bravo"); err != nil {
		t.Fatalf("退回之後，無關的新增要投影得成：%v", err)
	}
	if got := flat(e.rows("SELECT name FROM bots WHERE project_id = 'p1' AND deleted_at IS NULL AND managed_by = 'user' ORDER BY name")); got != "alfa,bravo" {
		t.Fatal(got)
	}
}

func TestDeletingAProjectRemovesItAndItsBots(t *testing.T) {
	e, store := seeded(t, "b1", "b2", "b3", "b4")
	allow, err := e.svc(store).DeleteFromConfig(bg, DeleteProject("p1", map[string]bool{"b1": true, "b2": true, "b3": true, "b4": true}))
	if err != nil {
		t.Fatal(err)
	}
	if len(allow.Bots) != 4 || !allow.Projects["p1"] || len(e.liveBots()) != 0 || len(e.liveProjects()) != 0 || len(mustGet(t, store).Projects) != 0 {
		t.Fatalf("%+v", allow)
	}
}

func TestAClearedTOMLTurnsEveryDeleteIntoARefusal(t *testing.T) {
	e, store := seeded(t, "b1")
	e.write(bareServer)
	for _, target := range []DeleteTarget{DeleteProject("p1", map[string]bool{"b1": true}), DeleteBot("b1")} {
		_, err := e.svc(store).DeleteFromConfig(bg, target)
		if !isNotInConfig(err) {
			t.Fatalf("%v", err)
		}
		if lc := DeleteErr(err); lc.HTTPStatus() != 409 || lc.Body["reason"] != "not_in_config" || !strings.Contains(lc.Body["message"].(string), "此刻不在 config.toml") {
			t.Fatalf("%+v", lc.Body)
		}
	}
	if len(e.liveBots()) != 1 || len(e.liveProjects()) != 1 {
		t.Fatal("nothing may move")
	}
}

func TestADeleteRefusesAnyRemovalItDidNotAskFor(t *testing.T) {
	e, store := seeded(t, "b1", "b2")
	e.write(configText("b1"))
	_, err := e.svc(store).DeleteFromConfig(bg, DeleteBot("b1"))
	if !isDeleteRefused(err) {
		t.Fatalf("%v", err)
	}
	if lc := DeleteErr(err); lc.Body["reason"] != "delete_refused" || !strings.HasPrefix(lc.Body["message"].(string), "拒絕刪除：這次只該拿掉 1 顆 bot／0 個專案") {
		t.Fatalf("%+v", lc.Body)
	}
	if len(e.liveBots()) != 2 || !strings.Contains(e.text(), "b1") {
		t.Fatalf("拒絕時 config 不能寫：%s", e.text())
	}
}

func TestAProjectDeleteRefusesBotsItDoesNotHold(t *testing.T) {
	e, store := seeded(t, "b1", "b2")
	_, err := e.svc(store).DeleteFromConfig(bg, DeleteProject("p1", map[string]bool{"b1": true}))
	if !isDeleteRefused(err) || !strings.Contains(err.Error(), "沒鎖住的 bot（b2）") {
		t.Fatalf("%v", err)
	}
	if len(e.liveBots()) != 2 || len(mustGet(t, store).Projects) != 1 {
		t.Fatal("nothing may move")
	}
}

func TestConcurrentDeletesAreSerializedNotMixed(t *testing.T) {
	for round := 0; round < 5; round++ {
		e, store := seeded(t, "b1", "b2", "b3", "b4")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		start := make(chan struct{})
		for i, id := range []string{"b1", "b2"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = e.svc(store).DeleteFromConfig(bg, DeleteBot(id))
			}()
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: %v %v", round, errs[0], errs[1])
		}
		if got := e.liveBotIDs(); got != "b3,b4" {
			t.Fatalf("round %d: %s", round, got)
		}
	}
}

func TestASingleRemovalStillProjects(t *testing.T) {
	e, _ := seeded(t, "b1", "b2", "b3", "b4")
	if err := e.projectText(configText("b1", "b2", "b3")); err != nil {
		t.Fatal(err)
	}
	if got := e.liveBotIDs(); got != "b1,b2,b3" {
		t.Fatal(got)
	}
}

func TestTheThresholdLetsNormalDeletesThrough(t *testing.T) {
	for _, c := range []struct {
		gone, total, max int
		want             bool
	}{{1, 20, MaxRemovedBots, false}, {2, 20, MaxRemovedBots, true}, {1, 1, MaxRemovedProjects, false}, {3, 20, MaxRemovedProjects, false}, {4, 20, MaxRemovedProjects, true}, {2, 4, MaxRemovedProjects, true}, {15, 15, MaxRemovedProjects, true}} {
		if got := tooMany(c.gone, c.total, c.max); got != c.want {
			t.Errorf("tooMany(%d,%d,%d)=%v", c.gone, c.total, c.max, got)
		}
	}
}

func TestABotInTheSupervisorProjectIsNeverSoftDeletedAndRaisesAnOpsAlert(t *testing.T) {
	e, store := seeded(t, "agm", "build", "triage", "other")
	e.owned.projects["p1"] = true
	e.write(configText("agm", "triage", "other"))
	err := e.project(store)
	refused := refusedOf(err)
	if refused == nil || strings.Join(refused.SupervisorChildren, ",") != "build" {
		t.Fatalf("%v", err)
	}
	if len(e.liveBots()) != 4 {
		t.Fatal("一顆都不能少")
	}
	if len(e.owned.alerts) != 1 || e.owned.alerts[0].reason != "supervisor_bot_removal_refused" || e.owned.alerts[0].subject != "build" || !strings.Contains(e.owned.alerts[0].detail, "（呼叫端：-）") {
		t.Fatalf("%+v", e.owned.alerts)
	}
}

func TestTwoSingleRemovalsInsideTheWindowAreCountedTogether(t *testing.T) {
	e, store := seeded(t, "b1", "b2", "b3", "b4", "b5", "b6")
	e.write(configText("b2", "b3", "b4", "b5", "b6"))
	if err := e.project(store); err != nil {
		t.Fatalf("第 1 顆照刪：%v", err)
	}
	e.write(configText("b3", "b4", "b5", "b6"))
	err := e.project(store)
	refused := refusedOf(err)
	if refused == nil || !refused.BotLimitExceeded || strings.Join(refused.Bots, ",") != "b2" || !strings.Contains(err.Error(), "前 60 秒內已經軟刪過 bot，這次又要再刪") {
		t.Fatalf("%v", err)
	}
	if e.deletedAt("b2") != "<nil>" {
		t.Fatal("第 2 顆不能刪")
	}
	found := false
	for _, a := range e.owned.alerts {
		found = found || a.reason == "projection_removal_refused" && a.subject == "b2"
	}
	if !found {
		t.Fatalf("%+v", e.owned.alerts)
	}
	e.exec("UPDATE bots SET deleted_at = ? WHERE id = 'b1'", db.IsoIn(-(RemovalWindowSecs + 5)))
	if err := e.project(store); err != nil {
		t.Fatalf("窗口外：%v", err)
	}
	if e.deletedAt("b2") == "<nil>" {
		t.Fatal("b2 is removed once the window has passed")
	}
}

func TestProjectedRowsCarryEveryConfigField(t *testing.T) {
	e := newEnv(t)
	e.write("[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\nmode = 'expert'\nspecialist_dispatch = false\nhanded_off_to = ' box '\n\n[projects.role_policy.manager]\nkeep_warm = true\ncontext_tokens = 200000\n\n[projects.deputy]\nbot_id = 'b2'\n\n[[projects.bots]]\nid = 'b1'\nname = 'lead'\nkind = 'claude'\nrole = 'manager'\n\n[[projects.bots]]\nid = 'b2'\nname = 'adv'\nkind = 'claude'\nrole = 'advisor'\nfast = true\nautostart = true\ninject_hooks = false\nauto_approve = false\nmanager_use = false\nargs = ['--a']\nherdr_session = 'default'\n\n[projects.bots.runtime_override]\nkeep_warm_after_min = 30\n\n[projects.bots.env]\nB = '2'\nA = '1'\n")
	token := 0
	svc := e.svc(e.load())
	svc.NewToken = func() string { token++; return "tok" + string(rune('0'+token)) }
	if err := svc.ProjectAtStartup(bg, false); err != nil {
		t.Fatal(err)
	}
	if got := flat(e.rows("SELECT id, path, label, host, position, handed_off_to, mode, role_policy_json, deputy_bot_id, deputy_after_sec, specialist_dispatch, deleted_at FROM projects")); got != `p1|/tmp|demo|remote|0|box|expert|{"manager":{"context_tokens":200000,"keep_warm":true}}|b2|180|0|<nil>` {
		t.Fatal(got)
	}
	want := `b1|p1|lead|claude|manager|0|[]|0|1|1|<nil>|{}|<nil>|0|1|<nil>|tok1,` +
		`b2|p1|adv|claude|advisor|1|["--a"]|1|0|0|<nil>|{"A":"1","B":"2"}|default|1|0|{"keep_warm_after_min":30}|tok2`
	if got := flat(e.rows("SELECT id, project_id, name, kind, role, fast, args_json, autostart, inject_hooks, auto_approve, identity, env_json, herdr_session, position, manager_use, runtime_override_json, hook_token FROM bots ORDER BY id")); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	if got := flat(e.rows("SELECT bot_id FROM conversations ORDER BY bot_id")); got != "b1,b2" {
		t.Fatal(got)
	}
	before := flat(e.rows("SELECT id, hook_token FROM bots ORDER BY id")) + flat(e.rows("SELECT id FROM conversations ORDER BY bot_id"))
	if err := svc.ProjectAtStartup(bg, false); err != nil {
		t.Fatal(err)
	}
	if after := flat(e.rows("SELECT id, hook_token FROM bots ORDER BY id")) + flat(e.rows("SELECT id FROM conversations ORDER BY bot_id")); after != before {
		t.Fatal("a reprojection keeps the token and the conversation")
	}
}

func TestUpdateAndProjectClearsADeputyThatNoLongerQualifies(t *testing.T) {
	e := newEnv(t)
	e.write("[server]\nlisten = '127.0.0.1:7788'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\nmode = 'expert'\n\n[projects.deputy]\nbot_id = 'b2'\n\n[[projects.bots]]\nid = 'b1'\nname = 'lead'\nkind = 'claude'\nrole = 'manager'\n\n[[projects.bots]]\nid = 'b2'\nname = 'adv'\nkind = 'claude'\nrole = 'advisor'\n")
	store := e.load()
	if err := e.project(store); err != nil {
		t.Fatal(err)
	}
	if err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error { c.Projects[0].Bots[1].Role = sp("executor"); return nil }); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, store).Projects[0].Deputy != nil || strings.Contains(e.text(), "deputy") {
		t.Fatalf("deputy must be cleared:\n%s", e.text())
	}
	if got := flat(e.rows("SELECT deputy_bot_id, deputy_after_sec FROM projects")); got != "<nil>|<nil>" {
		t.Fatal(got)
	}
}

func TestACanceledCallerNeverEntersTheCriticalSection(t *testing.T) {
	e, store := seeded(t, "b1")
	ctx, cancel := context.WithCancel(bg)
	cancel()
	leave, err := enter(bg)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc(store).UpdateAndProject(ctx, func(*config.Config) error { t.Error("must not run"); return nil }); err == nil {
		t.Fatal("a canceled caller waiting for the critical section gives up")
	}
	leave()
	if _, err := os.Stat(e.path); err != nil {
		t.Fatal(err)
	}
}
