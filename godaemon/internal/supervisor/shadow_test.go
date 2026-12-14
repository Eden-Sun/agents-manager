package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type baselineStep struct {
	Op  string `json:"op"`
	Arg string `json:"arg"`
	At  string `json:"at"`
}

type baseline struct {
	Scenario string         `json:"scenario"`
	Steps    []baselineStep `json:"steps"`
	InitSQL  string         `json:"init_sql"`
	FinalSQL string         `json:"final_sql"`
}

func loadBaseline(t *testing.T, name string) baseline {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "shadow", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var b baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	if b.Scenario != name || len(b.Steps) == 0 || b.InitSQL == "" || b.FinalSQL == "" {
		t.Fatalf("baseline %s is incomplete", name)
	}
	return b
}

func parseAt(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

type replayTurns struct {
	mu     sync.Mutex
	prompt func(bot string) (ports.PromptOut, error)
	calls  []string
}

func (f *replayTurns) PromptRelayedQueueable(_ context.Context, bot, _, crid string, _ *string, _ ports.QueueClass) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, bot+":"+crid)
	return f.prompt(bot)
}

func (f *replayTurns) PromptRelayed(_ context.Context, bot, _, crid string, _ []string, _ *string) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "relayed:"+bot+":"+crid)
	return f.prompt(bot)
}

func (f *replayTurns) RevokeQueuedTurn(context.Context, string, string) (bool, error) {
	return false, nil
}

func (f *replayTurns) AnnounceRevoked(context.Context, string, queue.Revoked) {}

func (f *replayTurns) BlockingQuotaHit(context.Context, string, string) (*quota.LimitHit, error) {
	return nil, nil
}

type replayQuota struct {
	hits map[string]*quota.LimitHit
}

func (f *replayQuota) TryLimitHitForBot(_ context.Context, bot string) (*quota.LimitHit, error) {
	return f.hits[bot], nil
}
func (f *replayQuota) NextResetForBot(context.Context, string) (*string, error) { return nil, nil }
func (f *replayQuota) BillingIdentity(context.Context, string) (*string, error) { return nil, nil }
func (f *replayQuota) QuotaBaseForHost(_ context.Context, _ string, kind string, identity *string) (string, error) {
	if identity == nil {
		return kind, nil
	}
	return kind + ":" + *identity, nil
}
func (f *replayQuota) SeedLimitHit(context.Context, string, string, string, string, *string) (bool, error) {
	return true, nil
}
func (f *replayQuota) RunningModel(context.Context, string) (*string, error) { return nil, nil }
func (f *replayQuota) LimitClearedSince(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (f *replayQuota) QuotaReading(context.Context, string) (*quota.Quota, error) { return nil, nil }
func (f *replayQuota) QuotaRecentlyHeld(string) bool                              { return false }

type replayJudge struct{}

func (replayJudge) ShadowSettled(context.Context, string, string, *string, string, *string) error {
	return nil
}
func (replayJudge) StuckSweep(context.Context) error { return nil }

type replayMaint struct{}

func (replayMaint) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	return nil, nil, nil
}

type replayFaults struct {
	mu sync.Mutex
	m  map[string]policy.RoleFault
}

func (f *replayFaults) Snapshot(role string) (policy.RoleFault, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[role]
	return v, ok
}

func (f *replayFaults) NoteNotifyRound(role string, failed map[string]struct{}, anyCompleted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.m[role]
	policy.NoteNotifyRound(&v, failed, anyCompleted)
	f.m[role] = v
}

type replaySwitch struct{}

func (replaySwitch) SwitchSupervisorCandidate(context.Context, string, string, *string) (bool, error) {
	return false, nil
}

type replayRun struct {
	promptSideEffects bool
	seededResponder   bool
	store             *db.CoreStore
	ctl               *controller.Controller
	now               time.Time
	turns             *replayTurns
	quota             *replayQuota
}

func noRun(string) (ports.PromptOut, error) {
	return ports.PromptOut{}, &ports.LcError{Kind: ports.LcConflict, Message: "bot has no active run", Body: map[string]any{"error": "conflict", "reason": "bot has no active run"}}
}

func newReplayRun(t *testing.T, b baseline) (*replayRun, string) {
	t.Helper()
	store, shadowPath := testdb.ShadowStore(t, "PRAGMA foreign_keys=OFF;\n"+b.InitSQL)
	r := &replayRun{store: store, turns: &replayTurns{prompt: noRun}, quota: &replayQuota{hits: map[string]*quota.LimitHit{}}}
	t.Cleanup(db.SetNowFunc(func() time.Time { return r.now }))
	ctl, err := controller.New(controller.Deps{
		Store:  store,
		Turns:  r.turns,
		Quota:  r.quota,
		Judge:  replayJudge{},
		Maint:  replayMaint{},
		Faults: &replayFaults{m: map[string]policy.RoleFault{}},
		Switch: replaySwitch{},
		Config: func() controller.Config {
			return controller.Config{NotifyIntervalSecs: 600, NotifyAckDeadlineSecs: 1800, NotifyMaxAttempts: 5, AssignmentQueueWaitSecs: 1800}
		},
		Emit: func(string, map[string]any) {},
		Lock: controller.NewOpLock(),
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:  func() time.Time { return r.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ctl = ctl
	return r, shadowPath
}

func (r *replayRun) play(t *testing.T, b baseline) {
	t.Helper()
	ctx := context.Background()
	for _, s := range b.Steps {
		r.now = parseAt(t, s.At)
		switch s.Op {
		case "dispatch":
			r.ctl.Dispatch(ctx, s.Arg)
		case "resume_quota_blocked":
			r.ctl.ResumeQuotaBlocked(ctx)
		case "on_turn_done":
			r.ctl.OnTurnDone(ctx, s.Arg, "completed")
		case "recover_unacked":
			r.ctl.RecoverUnacked(ctx)
		case "reassign_stale_approvals":
			if _, err := maint.ReassignStaleApprovals(ctx, r.store, s.Arg, func(string, map[string]any) {}); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unknown step %q", s.Op)
		}
	}
}

var tsPattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)

func tsToken(v string, t0 time.Time) string {
	return tsPattern.ReplaceAllStringFunc(v, func(m string) string {
		at, err := time.Parse(time.RFC3339Nano, m)
		if err != nil {
			return m
		}
		secs := math.Round(at.Sub(t0).Seconds())
		if math.Abs(secs) > 1e9 {
			return m
		}
		return fmt.Sprintf("<T0%+ds>", int64(secs))
	})
}

func normalizedCopy(t *testing.T, srcPath string, t0 time.Time) *sql.DB {
	t.Helper()
	src, err := sql.Open("sqlite", "file:"+srcPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	path := filepath.Join(t.TempDir(), "normalized.sqlite3")
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	out, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	out.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = out.Close() })
	tables := queryStrings(t, out, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if _, err := out.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		cols := queryStrings(t, out, "SELECT name FROM pragma_table_info(?) WHERE type='TEXT' OR type='' ORDER BY cid", table)
		for _, col := range cols {
			rows, err := out.Query(`SELECT rowid, "` + col + `" FROM "` + table + `" WHERE typeof("` + col + `")='text'`)
			if err != nil {
				t.Fatal(err)
			}
			type cell struct {
				id  int64
				val string
			}
			var cells []cell
			for rows.Next() {
				var c cell
				if err := rows.Scan(&c.id, &c.val); err != nil {
					t.Fatal(err)
				}
				if n := tsToken(c.val, t0); n != c.val {
					cells = append(cells, cell{c.id, n})
				}
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			for _, c := range cells {
				if _, err := out.Exec(`UPDATE "`+table+`" SET "`+col+`"=? WHERE rowid=?`, c.val, c.id); err != nil {
					t.Fatalf("normalize %s.%s: %v", table, col, err)
				}
			}
		}
	}
	return out
}

func queryStrings(t *testing.T, q *sql.DB, stmt string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(stmt, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func diffAgainstRust(t *testing.T, b baseline, shadowPath string, ignoreTables []string) shadow.DBDiffReport {
	t.Helper()
	t0 := parseAt(t, b.Steps[0].At)
	initDir, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+b.InitSQL)
	finalDir, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+b.FinalSQL)
	ulids := map[string]int{}
	rep, err := shadow.DiffDB(context.Background(), normalizedCopy(t, db.Path(initDir), t0), normalizedCopy(t, db.Path(finalDir), t0), normalizedCopy(t, shadowPath, t0), shadow.DiffOptions{NormalizeNewULIDs: true, NormalizedULIDs: ulids, IgnoreDBTables: ignoreTables})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func requireSameFinalState(t *testing.T, rep shadow.DBDiffReport) {
	t.Helper()
	if rep.RowsDiff == 0 {
		return
	}
	var lines []string
	for _, d := range rep.Diffs {
		lines = append(lines, d.Table+" "+d.RowKey+" "+d.Kind+" "+d.Column+" want="+d.Expected+" got="+d.Actual)
	}
	sort.Strings(lines)
	t.Fatalf("Go final DB differs from the Rust baseline in %d of %d rows:\n%s", rep.RowsDiff, rep.RowsCompared, strings.Join(lines, "\n"))
}

func replay(t *testing.T, name string, arrange func(*replayRun, baseline)) *replayRun {
	t.Helper()
	b := loadBaseline(t, name)
	r, shadowPath := newReplayRun(t, b)
	if arrange != nil {
		arrange(r, b)
	}
	r.play(t, b)
	if r.seededResponder {
		b.FinalSQL = withoutDefaultResponderSeed(t, b.FinalSQL)
	}
	var ignore []string
	if r.promptSideEffects {
		ignore = []string{"conversations"}
		requirePromptedBotsGotConversations(t, b, r.promptedBots())
	}
	rep := diffAgainstRust(t, b, shadowPath, ignore)
	requireSameFinalState(t, rep)
	if rep.RowsCompared == 0 {
		t.Fatalf("%s: the scenario changed no rows; the baseline proves nothing", name)
	}
	return r
}

func TestShadowReplayADispatchIntoAnExhaustedIdentityParksLikeRust(t *testing.T) {
	r := replay(t, "quota_park", func(r *replayRun, _ baseline) {
		r.seededResponder = true
		until := "2999-01-07T00:00:00Z"
		r.quota.hits["q1"] = &quota.LimitHit{Message: "You've reached your limit", Until: &until}
	})
	if len(r.turns.calls) != 0 {
		t.Fatalf("a parked assignment must not be prompted: %v", r.turns.calls)
	}
}

func TestShadowReplayAParkedAssignmentPastItsTimeIsResentLikeRust(t *testing.T) {
	r := replay(t, "quota_resume", func(r *replayRun, _ baseline) { r.promptSideEffects = true })
	if len(r.turns.calls) != 1 {
		t.Fatalf("the resend dispatches exactly once: %v", r.turns.calls)
	}
}

func TestShadowReplayTheConflictFuseAndAPlainDeferMatchRust(t *testing.T) {
	r := replay(t, "conflict_fuse", func(r *replayRun, _ baseline) { r.promptSideEffects = true })
	if len(r.turns.calls) != 2 {
		t.Fatalf("both assignments reach the prompt port: %v", r.turns.calls)
	}
}

func TestShadowReplayACompletedTurnSettlesLikeRust(t *testing.T) {
	replay(t, "settle_completed", nil)
}

func TestShadowReplayAnUnackedNotificationIsGivenUpOnceLikeRust(t *testing.T) {
	replay(t, "notify_gave_up", nil)
}

func TestShadowReplayStaleApprovalsMoveToPatrolLikeRust(t *testing.T) {
	replay(t, "failover_reassign", nil)
}

func (r *replayRun) promptedBots() []string {
	r.turns.mu.Lock()
	defer r.turns.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, c := range r.turns.calls {
		bot := strings.SplitN(c, ":", 2)[0]
		if !seen[bot] {
			seen[bot] = true
			out = append(out, bot)
		}
	}
	sort.Strings(out)
	return out
}

func requirePromptedBotsGotConversations(t *testing.T, b baseline, prompted []string) {
	t.Helper()
	initDir, _ := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+b.InitSQL)
	_, finalRO := testdb.Fresh(t, "PRAGMA foreign_keys=OFF;\n"+b.FinalSQL)
	before := map[string]bool{}
	for _, id := range queryStrings(t, openRO(t, db.Path(initDir)), "SELECT id FROM conversations") {
		before[id] = true
	}
	var created []string
	rows, err := finalRO.Query("SELECT id, bot_id FROM conversations ORDER BY bot_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, bot string
		if err := rows.Scan(&id, &bot); err != nil {
			t.Fatal(err)
		}
		if !before[id] {
			created = append(created, bot)
		}
	}
	if strings.Join(created, ",") != strings.Join(prompted, ",") {
		t.Fatalf("Rust's prompt path opened conversations for %v; Go prompted %v", created, prompted)
	}
}

func openRO(t *testing.T, path string) *sql.DB {
	t.Helper()
	q, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func withoutDefaultResponderSeed(t *testing.T, finalSQL string) string {
	t.Helper()
	lines := strings.Split(finalSQL, "\n")
	kept := lines[:0]
	dropped := 0
	for _, line := range lines {
		if strings.HasPrefix(line, `INSERT OR REPLACE INTO "supervisor_roles" `) && strings.Contains(line, "VALUES ('responder',NULL,") {
			dropped++
			continue
		}
		kept = append(kept, line)
	}
	if dropped != 1 {
		t.Fatalf("expected exactly one default responder row seeded by Rust's role_of_bot in the baseline, found %d", dropped)
	}
	return strings.Join(kept, "\n")
}
