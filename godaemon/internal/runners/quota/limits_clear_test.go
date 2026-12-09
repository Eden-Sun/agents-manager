package quota

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type clearRecorder struct {
	calls   []string
	ifOlder bool
	noteErr error
}

func (r *clearRecorder) ClearLimitHit(host, base string) {
	r.calls = append(r.calls, "clear:"+host+"/"+base)
}

func (r *clearRecorder) ClearLimitHitIfOlderThan(host, base string, _ time.Time) bool {
	r.calls = append(r.calls, "clear-if-older:"+host+"/"+base)
	return r.ifOlder
}

func (r *clearRecorder) ClearQuota(key string) {
	r.calls = append(r.calls, "push:"+key)
}

func (r *clearRecorder) NoteCleared(_ context.Context, botID string) error {
	r.calls = append(r.calls, "judge:"+botID)
	return r.noteErr
}

type unreadableCore struct{}

func (unreadableCore) Read(func(db.CoreConn) error) error { return errors.New("db gone") }

func TestClearingABotsLimitClearsItsOwnKeyThenPushesThenNotesTheJudge(t *testing.T) {
	store, _ := testdb.ShadowStore(t, botSeed)
	b1, _ := botsOf(t, store)
	rec := &clearRecorder{}
	d := ClearDeps{DB: store, Quotas: rec, Push: rec, Judge: rec, Ids: identitiesStub{}}
	if err := ClearLimitHitForBot(context.Background(), d, b1); err != nil {
		t.Fatal(err)
	}
	want := []string{"clear:mac_builder/codex:co1", "push:mac_builder/codex:co1", "judge:b1"}
	if !reflect.DeepEqual(rec.calls, want) {
		t.Fatalf("calls = %v, want %v (b1 runs as co1)", rec.calls, want)
	}
}

func TestAnUnreadableBotIsNeverClearedOrPushedOrNoted(t *testing.T) {
	rec := &clearRecorder{}
	d := ClearDeps{DB: unreadableCore{}, Quotas: rec, Push: rec, Judge: rec, Ids: identitiesStub{}}
	bot := db.Bot{ID: "b1", Kind: "codex"}
	if err := ClearLimitHitForBot(context.Background(), d, bot); err == nil {
		t.Fatal("unreadable bot: want an error")
	}
	if _, err := ClearLimitHitForBotIfOlderThan(context.Background(), d, bot, time.Now()); err == nil {
		t.Fatal("unreadable bot (older-than): want an error")
	}
	if len(rec.calls) != 0 {
		t.Fatalf("calls = %v, want none", rec.calls)
	}
}

func TestClearIfOlderThanPushesAndNotesOnlyWhenACleanHappened(t *testing.T) {
	store, _ := testdb.ShadowStore(t, botSeed)
	b1, _ := botsOf(t, store)
	success := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)

	rec := &clearRecorder{ifOlder: false}
	d := ClearDeps{DB: store, Quotas: rec, Push: rec, Judge: rec, Ids: identitiesStub{}}
	cleared, err := ClearLimitHitForBotIfOlderThan(context.Background(), d, b1, success)
	if err != nil || cleared {
		t.Fatalf("not cleared: got %v, %v", cleared, err)
	}
	if want := []string{"clear-if-older:mac_builder/codex:co1"}; !reflect.DeepEqual(rec.calls, want) {
		t.Fatalf("calls = %v, want %v (nothing pushed or noted)", rec.calls, want)
	}

	rec = &clearRecorder{ifOlder: true}
	d = ClearDeps{DB: store, Quotas: rec, Push: rec, Judge: rec, Ids: identitiesStub{}}
	cleared, err = ClearLimitHitForBotIfOlderThan(context.Background(), d, b1, success)
	if err != nil || !cleared {
		t.Fatalf("cleared: got %v, %v", cleared, err)
	}
	want := []string{"clear-if-older:mac_builder/codex:co1", "push:mac_builder/codex:co1", "judge:b1"}
	if !reflect.DeepEqual(rec.calls, want) {
		t.Fatalf("calls = %v, want %v", rec.calls, want)
	}
}

func TestAJudgeFailureAfterAClearIsReportedButTheClearStands(t *testing.T) {
	store, _ := testdb.ShadowStore(t, botSeed)
	b1, _ := botsOf(t, store)
	rec := &clearRecorder{noteErr: errors.New("judge down")}
	d := ClearDeps{DB: store, Quotas: rec, Push: rec, Judge: rec, Ids: identitiesStub{}}
	if err := ClearLimitHitForBot(context.Background(), d, b1); err == nil {
		t.Fatal("judge failure: want an error")
	}
	if len(rec.calls) != 3 {
		t.Fatalf("calls = %v, want the clear and push to have happened", rec.calls)
	}
}
