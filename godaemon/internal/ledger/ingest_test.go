package ledger

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const managementSeed = `INSERT INTO projects (id,path,label,created_at,mode,deputy_bot_id) VALUES ('p1','/test/p1','p1','t','expert','b3'),('p2','/test/p2','p2','t','parent_child',NULL);
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role) VALUES ('b1','p1','b1','claude','t','t','manager'),('b2','p1','b2','claude','t','t','executor'),('b3','p1','b3','claude','t','t','advisor'),('top','p2','top','claude','t','t',NULL);
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role,managed_by,parent_bot_id) VALUES ('kid','p1','kid','claude','t','t','manager','child','b1'),('tkid','p2','tkid','claude','t','t',NULL,'child','top');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role,deleted_at) VALUES ('old','p1','old','claude','t','t','manager','t');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('c1','b1','t');
INSERT INTO turns (id,conversation_id,origin,status,created_at) VALUES ('t1','c1','web','in_flight','t');
INSERT INTO messages (id,conversation_id,role,content,source,created_at) VALUES ('m1','c1','user','hi','web','t'),('m2','c1','user','hi','web','t'),('m3','c1','user','hi','web','t'),('m4','c1','user','hi','web','t');`

func managed(t *testing.T) *db.CoreStore {
	t.Helper()
	s, _ := testdb.ShadowStore(t, managementSeed)
	return s
}

func commit(t *testing.T, s *db.CoreStore, project string, in NewItem) Item {
	t.Helper()
	var out Item
	if err := inTx(context.Background(), s, func(tx *sql.Tx) (err error) {
		out, err = CommitInTx(context.Background(), tx, project, "user", nil, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAManagementMessageIsTakenInOnce(t *testing.T) {
	s, ctx := managed(t), context.Background()
	turn := "t1"
	first, err := IngestIfManagementMessage(ctx, s, "b1", "m1", &turn, "  請查 CI 失敗 \r\n第二行  ")
	if err != nil || first == nil {
		t.Fatal(first, err)
	}
	if first.CodeNo != 1 || first.Status != "untriaged" || first.Title != "請查 CI 失敗" || *first.OwnerBotID != "b1" || *first.SourceMessageID != "m1" || *first.SourceTurnID != "t1" ||
		first.Version != 1 || first.Ordinal != 0 || first.AccountableRole != "manager" {
		t.Fatalf("%+v", first)
	}
	if again, err := IngestIfManagementMessage(ctx, s, "b1", "m1", &turn, "請查 CI 失敗"); again != nil || err != nil {
		t.Fatal("the same message is a no-op", again, err)
	}
	if again, err := IngestUserMessage(ctx, s, "p1", "b3", "m1", nil, "別的字"); again != nil || err != nil {
		t.Fatal("whoever brings it", again, err)
	}
	if got := events(t, s, first.ID); !slices.Equal(got, []ev{{"ingest", "", "b1", "", "untriaged"}}) {
		t.Fatal(got)
	}
	second, err := IngestUserMessage(ctx, s, "p1", "b3", "m2", nil, strings.Repeat("中", 81))
	if err != nil || second.CodeNo != 2 || second.Title != strings.Repeat("中", 80) || second.SourceTurnID != nil {
		t.Fatalf("%+v %v", second, err)
	}
	if all := items(t, s, "1=1"); len(all) != 2 {
		t.Fatalf("%+v", all)
	}
}

func TestTheSameMessageArrivingTwiceAtOnceMakesOneItem(t *testing.T) {
	s := managed(t)
	var wg sync.WaitGroup
	made := make([]*Item, 6)
	for i := range made {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if made[i], err = IngestIfManagementMessage(context.Background(), s, "b1", "m1", nil, "x"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	made = slices.DeleteFunc(made, func(i *Item) bool { return i == nil })
	if len(made) != 1 || len(items(t, s, "1=1")) != 1 || len(events(t, s, made[0].ID)) != 1 {
		t.Fatalf("%+v", made)
	}
}

func TestOnlyWordsForTheManagementEntryAreTakenIn(t *testing.T) {
	s, ctx := managed(t), context.Background()
	for _, c := range [][3]string{
		{"b2", "m1", "做這個"}, {"kid", "m1", "做這個"}, {"tkid", "m1", "做這個"}, {"old", "m1", "做這個"}, {"ghost", "m1", "做這個"},
		{"b1", "m1", "any updates"}, {"b1", "m1", " any updates\n"}, {"b1", "m1", "/compact"}, {"b1", "m1", "  /compact keep the plan"},
	} {
		if got, err := IngestIfManagementMessage(ctx, s, c[0], c[1], nil, c[2]); got != nil || err != nil {
			t.Errorf("%v: %+v %v", c, got, err)
		}
	}
	if got := items(t, s, "1=1"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	for i, c := range [][3]string{{"b1", "m1", "any updates?"}, {"b3", "m2", "說明 /compact"}, {"top", "m3", "做這個"}} {
		if got, err := IngestIfManagementMessage(ctx, s, c[0], c[1], nil, c[2]); got == nil || err != nil || *got.OwnerBotID != c[0] {
			t.Errorf("%d %v: %+v %v", i, c, got, err)
		}
	}
}

func TestAKeepWarmTurnIsNotTakenInButTheSameWordsInANormalTurnAre(t *testing.T) {
	s, ctx := managed(t), context.Background()
	const ping = "keep-warm ping: reply with only \"ok\". Do not run tools or check anything."
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO turns (id,conversation_id,origin,status,client_request_id,created_at) VALUES ('kw1','c1','web','completed','keep-warm:2026-12-30T00:00:00.000Z:1','t'),('kw2','c1','web','completed','keepalive:old','t'),('n1','c1','web','completed',NULL,'t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	kw1, kw2, normal := "kw1", "kw2", "n1"
	if got, err := IngestIfManagementMessage(ctx, s, "b1", "m1", &kw1, ping); got != nil || err != nil {
		t.Fatal("a keep-warm turn is not taken in", got, err)
	}
	if got, err := IngestIfManagementMessage(ctx, s, "b3", "m2", &kw2, ping); got != nil || err != nil {
		t.Fatal("a legacy keep-warm turn is not taken in", got, err)
	}
	if got := items(t, s, "1=1"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	got, err := IngestIfManagementMessage(ctx, s, "b1", "m3", &normal, ping)
	if err != nil || got == nil || *got.OwnerBotID != "b1" || *got.SourceMessageID != "m3" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestTheOwnerIsJudgedByWhatTheTransactionSees(t *testing.T) {
	ctx := context.Background()
	b2, b1 := "b2", "b1"
	for name, write := range map[string]func(tx *sql.Tx, owner *string) error{
		"commit": func(tx *sql.Tx, owner *string) error {
			_, err := CommitInTx(ctx, tx, "p1", "user", nil, NewItem{Title: "x", OwnerBotID: owner})
			return err
		},
		"split": func(tx *sql.Tx, owner *string) error {
			_, err := SplitInTx(ctx, tx, "p1", "user", "m1", []NewItem{{Title: "x"}, {Title: "y", OwnerBotID: owner}})
			return err
		},
		"claim": func(tx *sql.Tx, owner *string) error {
			_, err := PatchInTx(ctx, tx, "p1", "L1", 1, "user", Patch{Op: "claim", OwnerBotID: owner})
			return err
		},
		"handback": func(tx *sql.Tx, owner *string) error {
			_, err := PatchInTx(ctx, tx, "p1", "L1", 1, "user", Patch{Op: "handback", OwnerBotID: owner})
			return err
		},
		"update": func(tx *sql.Tx, owner *string) error {
			_, err := PatchInTx(ctx, tx, "p1", "L1", 1, "user", Patch{Op: "update", OwnerBotID: owner})
			return err
		},
	} {
		s := managed(t)
		if _, err := IngestUserMessage(ctx, s, "p1", "b1", "m1", nil, "x"); err != nil {
			t.Fatal(err)
		}
		before := items(t, s, "1=1")
		err := inTx(ctx, s, func(tx *sql.Tx) error {
			if _, err := tx.Exec("UPDATE bots SET role='executor' WHERE id='b1'"); err != nil {
				return err
			}
			return write(tx, &b1)
		})
		var e *apierr.Error
		if !errors.As(err, &e) || e.Status != 400 || e.Body["message"] != "承辦人必須是這個專案的管理入口（管理者或副管理者），執行者不承辦帳本項目" {
			t.Errorf("%s: a manager demoted just before the write must be refused: %v", name, err)
		}
		if after := items(t, s, "1=1"); len(after) != 1 || *after[0].OwnerBotID != *before[0].OwnerBotID || after[0].Version != 1 {
			t.Errorf("%s: %+v", name, after)
		}
		if err := inTx(ctx, s, func(tx *sql.Tx) error {
			if _, err := tx.Exec("UPDATE projects SET deputy_bot_id='b2' WHERE id='p1'"); err != nil {
				return err
			}
			return write(tx, &b2)
		}); err != nil {
			t.Errorf("%s: a deputy named just before the write may own it: %v", name, err)
		}
	}
}

func TestItemsOfAnyoneNoLongerManagingGoBackToTheQueue(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		owner, change string
		reclaimed     bool
	}{
		"nothing changed, the manager": {"b1", "SELECT 1", false},
		"nothing changed, the deputy":  {"b3", "SELECT 1", false},
		"the deputy is deleted":        {"b3", "UPDATE bots SET deleted_at='t' WHERE id='b3'", true},
		"the deputy is replaced":       {"b3", "UPDATE projects SET deputy_bot_id=NULL WHERE id='p1'", true},
		"the manager is demoted":       {"b1", "UPDATE bots SET role='executor' WHERE id='b1'", true},
		"the manager becomes a child":  {"b1", "UPDATE bots SET managed_by='child', parent_bot_id='b3' WHERE id='b1'", true},
		"the project is deleted":       {"b1", "UPDATE projects SET deleted_at='t' WHERE id='p1'", true},
	} {
		s := managed(t)
		other := commit(t, s, "p2", NewItem{Title: "別的專案", OwnerBotID: str("top")})
		item := commit(t, s, "p1", NewItem{Title: "追蹤", OwnerBotID: str(c.owner)})
		answered := commit(t, s, "p1", NewItem{Title: "已答", Status: str("answered"), OwnerBotID: str(c.owner)})
		exec(t, s, c.change)
		got, err := ReclaimOrphanedItems(ctx, s)
		if err != nil {
			t.Fatal(name, err)
		}
		if !c.reclaimed {
			if len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].ID != item.ID || got[0].OwnerBotID != nil || got[0].Version != 2 || got[0].Status != "following" {
			t.Errorf("%s: %+v", name, got)
		}
		if e := events(t, s, item.ID); !slices.Equal(e, []ev{{"orphan_reclaim", c.owner, "", "following", "following"}}) {
			t.Errorf("%s: %v", name, e)
		}
		for _, kept := range []Item{other, answered} {
			if now := items(t, s, "id = ?", kept.ID)[0]; *now.OwnerBotID != *kept.OwnerBotID || now.Version != 1 {
				t.Errorf("%s: %+v must stay", name, now)
			}
		}
		if again, err := ReclaimOrphanedItems(ctx, s); err != nil || len(again) != 0 {
			t.Errorf("%s: a second pass has nothing left: %+v %v", name, again, err)
		}
	}
}
