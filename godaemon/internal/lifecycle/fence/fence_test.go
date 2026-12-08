package fence

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func p(s string) *string { return &s }

func gen(run string, session *string) Generation {
	return Generation{RunID: run, SessionID: session}
}

func expect(t *testing.T, got, want Ownership) {
	t.Helper()
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEventFromThisGenerationIsCurrent(t *testing.T) {
	now := gen("01RUN-B", p("s-new"))
	expect(t, Decide(now, EventIdentity{SessionID: p("s-new")}, nil), Ownership{Kind: Current})
	expect(t, Decide(now, EventIdentity{RunID: p("01RUN-B")}, nil), Ownership{Kind: Current})
	resuming := Generation{RunID: "01RUN-B", ResumeSessionID: p("s-old")}
	expect(t, Decide(resuming, EventIdentity{SessionID: p("s-old")}, nil), Ownership{Kind: Current})
}

func TestAnEventFromAnOlderRunIsStaleAndMayNotMutate(t *testing.T) {
	now := gen("01RUN-B", p("s-new"))
	out := Decide(now, EventIdentity{SessionID: p("s-old")}, p("01RUN-A"))
	expect(t, out, Ownership{Kind: Stale, PriorRunID: "01RUN-A", Why: WhyPriorSession})
	if out.MayMutate() {
		t.Fatal("stale may not mutate")
	}
	if _, ok := out.Admit("01RUN-B"); ok {
		t.Fatal("stale must not be admitted")
	}
	if Decide(now, EventIdentity{RunID: p("01RUN-A")}, nil).MayMutate() {
		t.Fatal("another run's process")
	}
}

func TestAResumedSessionIsToldApartByTheRunItsProcessWasStartedFor(t *testing.T) {
	resumed := Generation{RunID: "01RUN-B", SessionID: p("s-same"), ResumeSessionID: p("s-same")}
	expect(t, Decide(resumed, EventIdentity{RunID: p("01RUN-A"), SessionID: p("s-same")}, nil), Ownership{Kind: Stale, PriorRunID: "01RUN-A", Why: WhyOtherProcess})
	expect(t, Decide(resumed, EventIdentity{RunID: p("01RUN-B"), SessionID: p("s-same")}, nil), Ownership{Kind: Current})
	expect(t, Decide(resumed, EventIdentity{SessionID: p("s-same")}, nil), Ownership{Kind: Current})
}

func TestAnAdoptedRunDoesNotTrustTheRunIDItsProcessCarries(t *testing.T) {
	adopted := Generation{RunID: "01RUN-ADOPTED", SessionID: p("s-live"), Adopted: true}
	expect(t, Decide(adopted, EventIdentity{RunID: p("01RUN-STARTED"), SessionID: p("s-live")}, nil), Ownership{Kind: Current})
	if Decide(adopted, EventIdentity{RunID: p("01RUN-STARTED"), SessionID: p("s-old")}, p("01RUN-OLD")).MayMutate() {
		t.Fatal("old session")
	}
}

func TestAnUnprovableEventIsLetThroughNotGuessedAt(t *testing.T) {
	now := gen("01RUN-B", p("s-first"))
	cleared := Decide(now, EventIdentity{SessionID: p("s-after-clear")}, nil)
	expect(t, cleared, Ownership{Kind: Unproven, Why: WhyNoPriorRun})
	for _, o := range []Ownership{cleared, Decide(now, EventIdentity{}, nil), Decide(gen("01RUN-B", nil), EventIdentity{SessionID: p("s-x")}, nil)} {
		if a, ok := o.Admit("01RUN-B"); !ok || a.RunID() != "01RUN-B" {
			t.Fatalf("%+v must be admitted", o)
		}
	}
}

func TestDecideTrustsPriorCompletelyItIsTheCallersJobToVerifyIt(t *testing.T) {
	out := Decide(gen("01RUN-B", p("s-first")), EventIdentity{SessionID: p("s-y")}, p("01RUN-Z"))
	expect(t, out, Ownership{Kind: Stale, PriorRunID: "01RUN-Z", Why: WhyPriorSession})
}

func TestBlankIdentitiesCountAsMissing(t *testing.T) {
	expect(t, Decide(gen("01RUN-B", p("s-new")), EventIdentity{RunID: p("  "), SessionID: p(" ")}, nil), Ownership{Kind: Unproven, Why: WhyNoSession})
}

func TestTheZeroOwnershipAdmitsNothing(t *testing.T) {
	if _, ok := (Ownership{}).Admit("r"); ok {
		t.Fatal("zero value must fail closed")
	}
}

const (
	oldRun = "01ZZZZZZZZZZZZZZZZZZZZZZZZ"
	newRun = "01AAAAAAAAAAAAAAAAAAAAAAAA"
)

func TestClassifyFindsThePriorRunByInsertionOrderEvenWhenItsULIDSortsAfterTheCurrentOne(t *testing.T) {
	dir, _ := testdb.Fresh(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','b','claude','h1','t');
INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, started_at, ended_at) VALUES ('`+oldRun+`','b','exited','unknown','s-old','t','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('`+newRun+`','b','running','working','t');
`)
	conn, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx := context.Background()
	current := db.Run{ID: newRun, BotID: "b"}
	expect(t, Classify(ctx, conn, "b", current, EventIdentity{SessionID: p(" s-old ")}), Ownership{Kind: Stale, PriorRunID: oldRun, Why: WhyPriorSession})
	expect(t, Classify(ctx, conn, "b", current, EventIdentity{SessionID: p("s-unknown")}), Ownership{Kind: Unproven, Why: WhyNoPriorRun})
	expect(t, Classify(ctx, conn, "other", current, EventIdentity{SessionID: p("s-old")}), Ownership{Kind: Unproven, Why: WhyNoPriorRun})
	conn.Close()
	expect(t, Classify(ctx, conn, "b", current, EventIdentity{SessionID: p("s-old")}), Ownership{Kind: Unproven, Why: WhyLookupFailed})
}

func TestTheFenceMatchesTheRustSource(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/lifecycle/fence.rs")
	if err != nil {
		t.Fatal(err)
	}
	fold := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	src := fold(string(raw))
	for _, want := range []string{priorRunSQL, `"` + WhyOtherProcess + `"`, `"` + WhyPriorSession + `"`, `"` + WhyNoSession + `"`, `"` + WhyNoPriorRun + `"`, `"` + WhyLookupFailed + `"`} {
		if !strings.Contains(src, fold(want)) {
			t.Errorf("fence.rs 沒有：%s", want)
		}
	}
}
