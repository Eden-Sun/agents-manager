package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
)

func shadow(t *testing.T) (*db.CoreStore, context.Context) {
	t.Helper()
	return shadowStore(t, ""), context.Background()
}

func mustGet(t *testing.T, ctx context.Context, s *db.CoreStore) *Supervisor {
	t.Helper()
	sup, err := GetOrInit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	return sup
}

func TestTheRowIsCreatedOnceAndReadBackTheSame(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	a := mustGet(t, ctx, s)
	b := mustGet(t, ctx, s)
	if a.ID != SupervisorID {
		t.Fatalf("id = %q", a.ID)
	}
	if a.CreatedAt != b.CreatedAt {
		t.Fatal("a second call must not replace the row")
	}
	if a.Identity != "cc0" || a.Effort != "low" || a.ActiveModel != "fable" {
		t.Fatalf("defaults = %q %q %q", a.Identity, a.Effort, a.ActiveModel)
	}
}

func TestAnIntentWriteThatMatchesNoRowIsAnError(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	if err := SetDesiredRunning(ctx, s, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM supervisors WHERE id=?", SupervisorID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := SetDesiredRunning(ctx, s, false)
	if err == nil || !strings.Contains(err.Error(), "matched no supervisor row") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheWatchdogReportsGivingUpOnceAndARecoveryReArmsIt(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	if err := SetDesiredRunning(ctx, s, true); err != nil {
		t.Fatal(err)
	}
	if err := SetWatchdog(ctx, s, 5, nil); err != nil {
		t.Fatal(err)
	}
	ok, err := MarkWatchdogGaveUp(ctx, s, "CLI 起來就死")
	if err != nil || !ok {
		t.Fatalf("first tick must report: %v %v", ok, err)
	}
	for i := 0; i < 50; i++ {
		ok, err := MarkWatchdogGaveUp(ctx, s, "CLI 起來就死")
		if err != nil || ok {
			t.Fatalf("later ticks stay silent: %v %v", ok, err)
		}
	}
	sup := mustGet(t, ctx, s)
	if sup.WatchdogGaveUpAt == nil || sup.WatchdogLastError == nil || *sup.WatchdogLastError != "CLI 起來就死" {
		t.Fatalf("gave up = %+v", sup)
	}

	if err := SetWatchdog(ctx, s, 0, nil); err != nil {
		t.Fatal(err)
	}
	sup = mustGet(t, ctx, s)
	if sup.WatchdogGaveUpAt != nil || sup.WatchdogLastError != nil {
		t.Fatal("a recovery clears it")
	}
	if ok, err := MarkWatchdogGaveUp(ctx, s, "第二次"); err != nil || !ok {
		t.Fatalf("so a later outage is reported again: %v %v", ok, err)
	}

	if err := SetDesiredRunning(ctx, s, true); err != nil {
		t.Fatal(err)
	}
	sup = mustGet(t, ctx, s)
	if sup.WatchdogGaveUpAt != nil || sup.WatchdogAttempts != 0 || sup.WatchdogNextAt != nil {
		t.Fatalf("a new intent re-arms: %+v", sup)
	}

	if _, err := MarkWatchdogGaveUp(ctx, s, "第三次"); err != nil {
		t.Fatal(err)
	}
	next := "2099-01-01T00:00:00Z"
	if err := SetWatchdog(ctx, s, 5, &next); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, ctx, s).WatchdogGaveUpAt == nil {
		t.Fatal("a non-zero attempt count keeps the marker")
	}
}

func TestSwitchingBumpsTheGenerationAndSpendsTheBudget(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	until := "2099-01-01T00:00:00Z"
	gen, err := SetActiveModel(ctx, s, "opus", &until)
	if err != nil || gen != 1 {
		t.Fatalf("gen = %d, %v", gen, err)
	}
	sup := mustGet(t, ctx, s)
	if sup.ActiveModel != "opus" || sup.FallbackTries != 1 {
		t.Fatalf("after switch = %+v", sup)
	}
	if err := ClearFallbackBudget(ctx, s); err != nil {
		t.Fatal(err)
	}
	sup = mustGet(t, ctx, s)
	if sup.FallbackTries != 0 || sup.CooldownUntil != nil {
		t.Fatalf("after clear = %+v", sup)
	}
	if sup.Generation != 1 {
		t.Fatal("clearing the budget is not a switch")
	}
}

func TestTheLastWakeUpIsRememberedAcrossReads(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	if mustGet(t, ctx, s).LastNotifyAt != nil {
		t.Fatal("never woken yet")
	}
	if err := SetLastNotify(ctx, s, "2026-09-12T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, ctx, s).LastNotifyAt
	if got == nil || *got != "2026-09-12T10:00:00Z" {
		t.Fatalf("last notify = %v", got)
	}
}

func TestAStoredPersonaIsNeverOverwrittenByTheEmbeddedDefault(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	sup := mustGet(t, ctx, s)
	if sup.PersonaVersion != 0 || sup.PersonaText != nil {
		t.Fatal("a fresh install has none")
	}

	planted, err := SeedPersonaIfEmpty(ctx, s, "內嵌版 v1")
	if err != nil || !planted {
		t.Fatalf("seed = %v, %v", planted, err)
	}
	sup = mustGet(t, ctx, s)
	if sup.PersonaText == nil || *sup.PersonaText != "內嵌版 v1" || sup.PersonaVersion != 1 {
		t.Fatalf("seeded = %+v", sup)
	}
	if sup.PersonaSource == nil || *sup.PersonaSource != "embedded" {
		t.Fatal("source must be embedded")
	}
	if sup.PersonaSeedHash == nil || sup.PersonaHash == nil || *sup.PersonaSeedHash != *sup.PersonaHash {
		t.Fatal("it remembers which embedded text it came from")
	}

	v, err := SetPersona(ctx, s, "使用者改過的 v2", "api", nil)
	if err != nil || v != 2 {
		t.Fatalf("set persona = %d, %v", v, err)
	}

	planted, err = SeedPersonaIfEmpty(ctx, s, "內嵌版 v1")
	if err != nil || planted {
		t.Fatalf("seeding must be refused once there is a persona: %v %v", planted, err)
	}
	sup = mustGet(t, ctx, s)
	if *sup.PersonaText != "使用者改過的 v2" || sup.PersonaVersion != 2 || *sup.PersonaSource != "api" {
		t.Fatalf("after refused seed = %+v", sup)
	}
	if *sup.PersonaHash != persona.Hash("使用者改過的 v2") {
		t.Fatal("hash follows the stored text")
	}
	if *sup.PersonaSeedHash != persona.Hash("內嵌版 v1") {
		t.Fatal("seed hash keeps the embedded text")
	}

	seed := persona.Hash("內嵌版 v3")
	v, err = SetPersona(ctx, s, "內嵌版 v3", "embedded", &seed)
	if err != nil {
		t.Fatal(err)
	}
	sup = mustGet(t, ctx, s)
	if v != 3 || *sup.PersonaText != "內嵌版 v3" {
		t.Fatalf("explicit embedded write = %d %q", v, *sup.PersonaText)
	}
}

func TestEverySummaryIsKeptAsAVersionedNote(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	if v, err := SetSummary(ctx, s, "第一版"); err != nil || v != 1 {
		t.Fatalf("v1 = %d, %v", v, err)
	}
	if v, err := SetSummary(ctx, s, "第二版"); err != nil || v != 2 {
		t.Fatalf("v2 = %d, %v", v, err)
	}
	sup := mustGet(t, ctx, s)
	if sup.Summary == nil || *sup.Summary != "第二版" {
		t.Fatalf("summary = %v", sup.Summary)
	}
	if n := countHandoffNotes(t, ctx, s); n != 2 {
		t.Fatalf("notes = %d, want 2", n)
	}
}

func countHandoffNotes(t *testing.T, ctx context.Context, s *db.CoreStore) int {
	t.Helper()
	var n int
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM supervisor_notes WHERE kind='handoff'")
		if err != nil {
			return err
		}
		defer rows.Close()
		rows.Next()
		return rows.Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAFailedHandoffNoteWriteDoesNotCommitTheSummaryVersion(t *testing.T) {
	t.Parallel()
	const failSecondNote = "CREATE TRIGGER fail_handoff_note BEFORE INSERT ON supervisor_notes WHEN NEW.kind='handoff' AND NEW.version=2 BEGIN SELECT RAISE(ABORT, 'injected note failure'); END;"
	s := shadowStore(t, failSecondNote)
	ctx := context.Background()
	mustGet(t, ctx, s)
	if _, err := SetSummary(ctx, s, "第一版"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSummary(ctx, s, "第二版"); err == nil {
		t.Fatal("the note write must fail")
	}
	sup := mustGet(t, ctx, s)
	if sup.Summary == nil || *sup.Summary != "第一版" {
		t.Fatalf("a summary without its audit note must roll back: %v", sup.Summary)
	}
	if sup.SummaryVersion != 1 {
		t.Fatalf("a failed note write must not consume a version: %d", sup.SummaryVersion)
	}
	if n := countHandoffNotes(t, ctx, s); n != 1 {
		t.Fatalf("notes = %d, want 1", n)
	}
}

func TestHandoffNotesKeepOnlyTheMostRecent(t *testing.T) {
	t.Parallel()
	s, ctx := shadow(t)
	mustGet(t, ctx, s)
	for n := int64(1); n <= HandoffNotesKept+5; n++ {
		if v, err := SetSummary(ctx, s, fmt.Sprintf("第%d版", n)); err != nil || v != n {
			t.Fatalf("version = %d, %v", v, err)
		}
	}
	if n := countHandoffNotes(t, ctx, s); int64(n) != HandoffNotesKept {
		t.Fatalf("notes = %d, want %d", n, HandoffNotesKept)
	}
	bodies := queryStrings(t, s, `SELECT body FROM supervisor_notes WHERE kind='handoff' ORDER BY version`)
	last := fmt.Sprintf("第%d版", HandoffNotesKept+5)
	if len(bodies) == 0 || bodies[0] != "第6版" || bodies[len(bodies)-1] != last {
		t.Fatalf("the oldest five were pruned: %v", bodies)
	}
	if sum := mustGet(t, ctx, s).Summary; sum == nil || *sum != last {
		t.Fatalf("the current summary is untouched: %v", sum)
	}
}

func TestSQLMatchesTheRustStoreVerbatim(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/store.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, stmt := range map[string]string{
		"selectSupervisor":        selectSupervisor,
		"insertSupervisorDefault": insertSupervisorDefault,
		"setEnv":                  setEnv,
		"setStatus":               setStatus,
		"setStatusDetail":         setStatusDetail,
		"setDesiredRunning":       setDesiredRunning,
		"setWatchdog":             setWatchdog,
		"markWatchdogGaveUp":      markWatchdogGaveUp,
		"setLastNotify":           setLastNotify,
		"setPersona":              setPersona,
		"selectPersonaVersion":    selectPersonaVersion,
		"seedPersonaFrom":         seedPersonaFrom,
		"setActiveModel":          setActiveModel,
		"selectGeneration":        selectGeneration,
		"bumpGeneration":          bumpGeneration,
		"clearFallbackBudget":     clearFallbackBudget,
		"setQuotaReset":           setQuotaReset,
		"setSummary":              setSummary,
		"insertHandoffNote":       insertHandoffNote,
		"pruneHandoffNotes":       pruneHandoffNotes,
		"selectRequestByKey":      selectRequestByKey,
		"insertRequest":           insertRequest,
		"listRequests":            listRequests,
		"insertAssignmentLinked":  insertAssignmentLinked,
		"setTurnError":            setTurnError,
		"listAssignmentsPage":     listAssignmentsPage,
		"openAssignments":         openAssignments,
	} {
		if !strings.Contains(rust, stmt) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}
