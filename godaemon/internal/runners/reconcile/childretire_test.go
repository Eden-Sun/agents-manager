package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type retireRoutes struct {
	fence   *ports.HostFence
	session *ports.SessionID
	err     error
}

func (r *retireRoutes) CurrentFence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return r.fence, r.err
}

func (r *retireRoutes) SessionForRun(context.Context, ports.RunID) (*ports.SessionID, error) {
	return r.session, r.err
}

type retireHerdr struct {
	mu    sync.Mutex
	panes map[string]bool
	err   error
	asked []string
}

func (h *retireHerdr) PaneGet(_ context.Context, _ ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, session+"/"+paneID)
	if h.err != nil {
		return nil, h.err
	}
	if h.panes[paneID] {
		return &ports.HerdrPaneInfo{}, nil
	}
	return nil, nil
}

type retireOwned struct {
	bots map[string]string
}

func (o retireOwned) Owns(b db.Bot) bool { _, ok := o.bots[b.ID]; return ok }

func (o retireOwned) Role(b db.Bot) string { return o.bots[b.ID] }

type retireDrafts struct {
	mu   sync.Mutex
	keys []string
}

func (d *retireDrafts) ClearKeys(_ context.Context, keys []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.keys = append(d.keys, keys...)
}

type retireMaint struct {
	active bool
	err    error
}

func (m retireMaint) HerdrMaintenanceActive(context.Context) (bool, error) { return m.active, m.err }

type retireEnv struct {
	*env
	c        *ChildRetire
	routes   *retireRoutes
	herdr    *retireHerdr
	owned    retireOwned
	ownedErr error
	drafts   *retireDrafts
	events   *recorder
	clock    *portstest.FakeClock
	log      *bytes.Buffer
	after    int
}

func newRetireEnv(t *testing.T) *retireEnv {
	t.Helper()
	return newRetireEnvOn(newEnv(t))
}

func newRetireEnvOn(e *env) *retireEnv {
	t := e.t
	t.Helper()
	fence, session := ports.HostFence{HostID: "local", Generation: 1}, ports.SessionID("test")
	re := &retireEnv{
		env:    e,
		routes: &retireRoutes{fence: &fence, session: &session},
		herdr:  &retireHerdr{panes: map[string]bool{}},
		owned:  retireOwned{bots: map[string]string{}},
		drafts: &retireDrafts{},
		events: newRecorder(),
		clock:  portstest.NewFakeClock(ports.UnixMillis(time.Date(2026, 9, 24, 13, 0, 10, 0, time.UTC).UnixMilli())),
		log:    &bytes.Buffer{},
	}
	c, err := NewChildRetire(retireDeps(re))
	if err != nil {
		t.Fatal(err)
	}
	re.c = c
	return re
}

func retireDeps(re *retireEnv) RetireDeps {
	return RetireDeps{
		Store:  re.store,
		Routes: re.routes,
		Herdr:  re.herdr,
		Owned: func(context.Context) (RetireOwned, error) {
			if re.ownedErr != nil {
				return nil, re.ownedErr
			}
			return re.owned, nil
		},
		Maintenance:  retireMaint{},
		Drafts:       re.drafts,
		Events:       re.events,
		Clock:        re.clock,
		BootID:       func() string { return "boot-1" },
		AfterRetired: func() { re.after++ },
		Log:          slog.New(slog.NewTextHandler(re.log, nil)),
	}
}

func (re *retireEnv) child() string {
	re.t.Helper()
	id := re.bot(fmt.Sprintf("kid-%d", re.n), "claude", "p-local")
	re.exec("UPDATE bots SET managed_by='child' WHERE id=?", id)
	return id
}

func (re *retireEnv) retire(id, why string, mode RetireMode) RetireOutcome {
	re.t.Helper()
	out, err := re.c.Retire(context.Background(), id, why, mode)
	if err != nil {
		re.t.Fatal(err)
	}
	return out
}

func (re *retireEnv) deleted(id string) bool {
	re.t.Helper()
	return re.scalar("SELECT deleted_at IS NOT NULL FROM bots WHERE id=?", id) == int64(1)
}

func (re *retireEnv) records(id string) int64 {
	re.t.Helper()
	return re.scalar("SELECT COUNT(*) FROM intents WHERE kind='retire_child' AND subject_id=?", id).(int64)
}

func (re *retireEnv) payload(id string) map[string]any {
	re.t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(re.scalar("SELECT payload_json FROM intents WHERE kind='retire_child' AND subject_id=?", id).(string)), &p); err != nil {
		re.t.Fatal(err)
	}
	return p
}

var callSiteRE = regexp.MustCompile(`^godaemon/internal/runners/reconcile/childretire_test\.go:(\d+)$`)

func callSiteLine(t *testing.T, site any) int {
	t.Helper()
	text, _ := site.(string)
	m := callSiteRE.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("call site %q is not a line of this test file", text)
	}
	line, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestRetiringAChildClearsItsComposerDraft(t *testing.T) {
	re := newRetireEnv(t)
	kid, other := re.child(), re.child()
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireRetired {
		t.Fatal(out)
	}
	if !slices.Equal(re.drafts.keys, []string{"bot:" + kid}) {
		t.Fatalf("only the retired child's draft is cleared: %v (other %s)", re.drafts.keys, other)
	}
	if ev, ok := re.events.find(func(ev event) bool { return ev.kind == "project_changed" }); !ok || ev.data["project_id"] != "p-local" {
		t.Fatalf("%+v", re.events.snapshot())
	}
	guarded := re.child()
	re.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', '/tmp/share-kid', ?)", guarded, db.Now())
	if out := re.retire(guarded, "reconcile_agent_gone", RetireImplicit); out != RetireShareBot {
		t.Fatal(out)
	}
	if len(re.drafts.keys) != 1 || len(re.events.snapshot()) != 1 {
		t.Fatalf("a guarded child keeps its draft and announces nothing: %v %+v", re.drafts.keys, re.events.snapshot())
	}
}

func TestAnImplicitRetirementNeverSoftDeletesAShareBot(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', '/tmp/share-kid', ?)", kid, db.Now())
	for _, why := range []string{"reconcile_agent_gone", "herdr_maintenance_closed"} {
		if out := re.retire(kid, why, RetireImplicit); out != RetireShareBot {
			t.Fatal(why, out)
		}
	}
	if re.deleted(kid) || re.records(kid) != 0 {
		t.Fatal("the share bot is still there")
	}
	plain := re.child()
	re.hide("shared_bots")
	if out := re.retire(plain, "reconcile_agent_gone", RetireImplicit); out != RetireShareBot {
		t.Fatalf("an unreadable share table keeps the child: %s", out)
	}
	re.unhide("shared_bots")
	if re.deleted(plain) {
		t.Fatal("kept")
	}
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired {
		t.Fatalf("an explicit retirement is not guarded: %s", out)
	}
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireAlreadyGone {
		t.Fatalf("a deleted bot is already gone before any guard is asked: %s", out)
	}
}

func TestARetirementLeavesOneRetireChildRecord(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	first, _ := re.c.Retire(context.Background(), kid, "promoted", RetireExplicit)
	if second := re.retire(kid, "promoted", RetireExplicit); first != RetireRetired || second != RetireAlreadyGone {
		t.Fatal(first, second)
	}
	if re.records(kid) != 1 {
		t.Fatal(re.records(kid))
	}
	if got := re.strings("SELECT status || '|' || host FROM intents WHERE kind='retire_child' AND subject_id=?", kid); !slices.Equal(got, []string{"done|local"}) {
		t.Fatal(got)
	}
	created := re.scalar("SELECT created_at FROM intents WHERE kind='retire_child' AND subject_id=?", kid).(string)
	if deleted := re.scalar("SELECT deleted_at FROM bots WHERE id=?", kid).(string); created > deleted {
		t.Fatalf("record first: %s vs %s", created, deleted)
	}
	p := re.payload(kid)
	want := map[string]any{"why": "promoted", "cause": "promoted", "mode": "explicit", "requested_by": "-", "boot_id": "boot-1", "name": "kid-0",
		"project_id": "p-local", "parent_bot_id": nil, "pane": "unknown", "last_run": nil}
	for k, v := range want {
		if p[k] != v {
			t.Fatalf("%s = %v, want %v (%v)", k, p[k], v, p)
		}
	}
	callSiteLine(t, p["call_site"])
	if len(p) != len(want)+1 {
		t.Fatalf("unexpected payload keys: %v", p)
	}
	if re.c.retireMissing() != RetireAlreadyGone {
		t.Fatal("a bot that never existed is already gone")
	}
}

func (c *ChildRetire) retireMissing() RetireOutcome {
	out, _ := c.Retire(context.Background(), "no-such-bot", "promoted", RetireExplicit)
	return out
}

func TestRetirementRecordIsInsertedBeforeSoftDelete(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	if _, err := re.raw.Exec(`CREATE TRIGGER retire_child_record_precedes_delete
             BEFORE UPDATE OF deleted_at ON bots
             WHEN NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL
               AND NOT EXISTS (SELECT 1 FROM intents WHERE kind = 'retire_child' AND subject_id = NEW.id)
             BEGIN SELECT RAISE(ABORT, 'retire_child record must precede bot disappearance'); END`); err != nil {
		t.Fatal(err)
	}
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired || !re.deleted(kid) {
		t.Fatal(out)
	}
	if n := re.scalar("SELECT COUNT(*) FROM intents WHERE kind='retire_child' AND subject_id=? AND status='done'", kid); n != int64(1) {
		t.Fatal(n)
	}
}

func TestAChildRestoredAfterReconcileChecksItIsNotRetiredByTheStalePass(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(id string) {
		if id != kid {
			t.Errorf("race point for %s", id)
		}
		if err := re.store.Write(context.Background(), func(q db.CoreConn) error {
			if _, err := q.ExecContext(context.Background(), "UPDATE bots SET deleted_at=? WHERE id=? AND deleted_at IS NULL", db.Now(), kid); err != nil {
				return err
			}
			if _, err := q.ExecContext(context.Background(), "UPDATE bots SET deleted_at=NULL WHERE id=?", kid); err != nil {
				return err
			}
			_, err := RecordRetirementGraceOn(context.Background(), q, kid)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireProtected {
		t.Fatalf("the committed restore grace blocks this stale retirement: %s", out)
	}
	if re.deleted(kid) || re.records(kid) != 0 || re.after != 0 || len(re.drafts.keys) != 0 {
		t.Fatal("a rejected retirement leaves the child and no audit row")
	}
}

func TestAChildHandedOffAfterReconcileChecksItIsNotRetiredByTheStalePass(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(string) { re.exec("UPDATE projects SET handed_off_to='remote' WHERE id='p-local'") }
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireHandedOff {
		t.Fatalf("the committed handoff blocks this stale retirement: %s", out)
	}
	if re.deleted(kid) || re.records(kid) != 0 {
		t.Fatal("kept, no record")
	}
	re.c.beforeTx = nil
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireHandedOff || re.deleted(kid) {
		t.Fatalf("the first lookup sees the handoff too: %s", out)
	}
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired {
		t.Fatalf("an explicit retirement ignores the handoff: %s", out)
	}
	if p := re.payload(kid); p["pane"] != "unknown" {
		t.Fatalf("a handed-off bot's pane is never asked for: %v", p)
	}
}

func TestOnlyAnObservedCloseOfAPaneThatIsGoneCountsAsDeliberate(t *testing.T) {
	t.Parallel()
	s := func(v string) *string { return &v }
	why := "reconcile_run_already_ended"
	for _, c := range []struct {
		why    string
		reason *string
		pane   RetirePane
		want   string
	}{
		{why, s("pane exited"), RetirePaneGone, "pane_closed"},
		{why, s("workspace closed"), RetirePaneGone, "pane_closed"},
		{"reconcile_agent_gone", s("pane exited"), RetirePaneGone, "pane_closed"},
		{why, s("pane exited"), RetirePanePresent, "agent_missing"},
		{why, s("pane exited"), RetirePaneUnknown, "unconfirmed"},
		{why, s("pane gone"), RetirePaneGone, "unconfirmed"},
		{"reconcile_agent_gone", s("agent not found during reconcile"), RetirePaneGone, "unconfirmed"},
		{why, nil, RetirePaneGone, "unconfirmed"},
		{"reconcile_agent_gone", s("agent not found during reconcile"), RetirePanePresent, "agent_missing"},
		{"promoted", nil, RetirePaneUnknown, "promoted"},
		{"promote_recovered", nil, RetirePanePresent, "promoted"},
		{"herdr_maintenance_closed", s("pane exited"), RetirePaneGone, "herdr_restarted"},
		{"parent_replaced_child", s("pane exited"), RetirePaneGone, "parent_replaced_child"},
		{why, nil, RetirePanePresent, "agent_missing"},
	} {
		if got := RetireCause(c.why, c.reason, c.pane); got != c.want {
			t.Fatalf("%s %v %s = %s, want %s", c.why, c.reason, c.pane, got, c.want)
		}
	}
}

func TestAChildAdoptedAfterTheRetirementWasDecidedIsNotRetired(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(string) {
		re.exec("INSERT INTO runs (id, bot_id, state, pane_id, started_at) VALUES ('adopted',?,'running','w1:p1',?)", kid, db.Now())
	}
	if out := re.retire(kid, "herdr_maintenance_closed", RetireImplicit); out != RetireProtected {
		t.Fatal(out)
	}
	if re.deleted(kid) || re.records(kid) != 0 {
		t.Fatal("the adopted child is still there and no record claims otherwise")
	}
	if !strings.Contains(re.log.String(), "it came back with a live run") {
		t.Fatal(re.log.String())
	}
	re.c.beforeTx = func(string) { re.exec("UPDATE bots SET deleted_at=? WHERE id=?", db.Now(), kid) }
	re.exec("UPDATE runs SET state='exited' WHERE id='adopted'")
	if out := re.retire(kid, "herdr_maintenance_closed", RetireImplicit); out != RetireAlreadyGone || re.records(kid) != 0 {
		t.Fatalf("someone else deleted it first: %s", out)
	}
	re.exec("UPDATE bots SET deleted_at=NULL WHERE id=?", kid)
	re.exec("UPDATE runs SET state='running' WHERE id='adopted'")
	re.c.beforeTx = nil
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired {
		t.Fatalf("an explicit retirement is unaffected by a live run: %s", out)
	}
}

func TestAnUnwritableRecordKeepsTheChild(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	if _, err := re.raw.Exec("CREATE TRIGGER am_test_no_intents BEFORE INSERT ON intents BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := re.c.Retire(context.Background(), kid, "promoted", RetireExplicit); err == nil {
		t.Fatal("the write error is returned")
	}
	if re.deleted(kid) || re.after != 0 || len(re.drafts.keys) != 0 || len(re.events.snapshot()) != 0 {
		t.Fatal("deleted_at rolls back with the record")
	}
	if _, err := re.raw.Exec("DROP TRIGGER am_test_no_intents"); err != nil {
		t.Fatal(err)
	}
	if _, err := re.raw.Exec("CREATE TRIGGER am_test_no_delete BEFORE UPDATE OF deleted_at ON bots BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := re.c.Retire(context.Background(), kid, "promoted", RetireExplicit); err == nil || re.records(kid) != 0 {
		t.Fatalf("a failed soft delete rolls the record back: %v", err)
	}
}

func TestEveryRetirementLogsTheCallSiteAndTheReason(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	out, _ := re.c.Retire(context.Background(), kid, "test_reason", RetireExplicit)
	if out != RetireRetired || !re.deleted(kid) {
		t.Fatal(out)
	}
	var line string
	for _, l := range strings.Split(re.log.String(), "\n") {
		if strings.Contains(l, "child retired") {
			line = l
		}
	}
	for _, want := range []string{"why=test_reason", fmt.Sprintf("childretire_test.go:%d", callSiteLine(t, re.payload(kid)["call_site"])), "http=-", "cause=unconfirmed", "mode=explicit", "bot_id=" + kid} {
		if !strings.Contains(line, want) {
			t.Fatalf("%q missing from %q", want, line)
		}
	}
	if out := re.retire(kid, "again", RetireExplicit); out != RetireAlreadyGone || strings.Count(re.log.String(), "child retired") != 1 {
		t.Fatal("a retired child is not written twice")
	}
	web := re.child()
	if _, err := re.c.Retire(configcheck.WithHTTPCaller(context.Background(), "DELETE /api/bots/x"), web, "test_reason", RetireExplicit); err != nil {
		t.Fatal(err)
	}
	if p := re.payload(web); p["requested_by"] != "DELETE /api/bots/x" || !strings.Contains(re.log.String(), `http="DELETE /api/bots/x"`) {
		t.Fatalf("%v %s", p, re.log.String())
	}
}

func TestRetirementThroughTheIngressPortKeepsTheCallersLine(t *testing.T) {
	re := newRetireEnv(t)
	kid, promoted := re.child(), re.child()
	unreadable, err := re.c.RetireChild(context.Background(), kid, "test_reason")
	if err != nil || unreadable || !re.deleted(kid) || re.after != 1 {
		t.Fatal(unreadable, err, re.after)
	}
	if p := re.payload(kid); p["mode"] != "implicit" {
		t.Fatal(p)
	}
	here := callSiteLine(t, re.payload(kid)["call_site"])
	retired, err := re.c.RetireExplicitly(context.Background(), promoted, "promoted")
	if err != nil || !retired || re.after != 2 {
		t.Fatal(retired, err, re.after)
	}
	if p := re.payload(promoted); p["mode"] != "explicit" || callSiteLine(t, p["call_site"]) <= here {
		t.Fatalf("each entry point records its own caller's line: %v after line %d", p, here)
	}
	if retired, err := re.c.RetireExplicitly(context.Background(), promoted, "promoted"); err != nil || retired || re.after != 2 {
		t.Fatal("already gone is not a second retirement")
	}
	re.ownedErr = errors.New("db is locked")
	held := re.child()
	if unreadable, err := re.c.RetireChild(context.Background(), held, "reconcile_agent_gone"); err != nil || !unreadable || re.deleted(held) || re.after != 2 {
		t.Fatalf("an unreadable ownership asks for a deferred pass: %v %v", unreadable, err)
	}
	if active, err := re.c.HerdrMaintenanceActive(context.Background()); active || err != nil {
		t.Fatal(active, err)
	}
}

func TestAnAGMChildIsNotRetiredImplicitlyAndPatrolHearsOnce(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.exec("UPDATE bots SET parent_bot_id='agm' WHERE id=?", kid)
	re.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r-old',?,'exited','idle',NULL,?)", kid, db.Now())
	re.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at) VALUES ('r-new',?,'exited','working','w1:p7',?)", kid, db.Now())
	re.owned.bots[kid] = "AGM 開出去的子 agent"
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireRefused {
		t.Fatal(out)
	}
	re.clock.Advance(40 * time.Second)
	if out := re.retire(kid, "reconcile_run_already_ended", RetireImplicit); out != RetireRefused || re.deleted(kid) || re.records(kid) != 0 {
		t.Fatal(out)
	}
	rows := re.strings("SELECT event_key || '|' || kind || '|' || bot_id || '|' || state FROM supervisor_inbox")
	if want := fmt.Sprintf("child_retire_refused:%s:%d|child_retire_refused:%s|pending", kid, re.clock.Now().Unix()/3600, kid); len(rows) != 1 || rows[0] != strings.Replace(want, "|child_retire_refused:"+kid, "|child_retire_refused|"+kid, 1) {
		t.Fatalf("%v", rows)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(re.scalar("SELECT payload_json FROM supervisor_inbox").(string)), &p); err != nil {
		t.Fatal(err)
	}
	last, _ := p["last_run"].(map[string]any)
	if p["bot_id"] != kid || p["name"] != "kid-0" || p["project_id"] != "p-local" || p["parent_bot_id"] != "agm" || p["role"] != "AGM 開出去的子 agent" ||
		p["why"] != "reconcile_agent_gone" || last["state"] != "exited" || last["agent_status"] != "working" || last["pane_id"] != "w1:p7" || len(p) != 8 {
		t.Fatalf("%v", p)
	}
	if want := "daemon 沒有刪它：這顆是 AGM 的（AGM 開出去的子 agent），隱式退役要人決定。確定不要了就 `agm bot delete " + kid + " --confirm-supervisor`；還要用就查它的 pane 為什麼不見了"; p["action"] != want {
		t.Fatalf("%v", p["action"])
	}
	if !strings.Contains(re.log.String(), "refused to retire an AGM child; patrol notified") {
		t.Fatal(re.log.String())
	}
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired {
		t.Fatalf("an explicit retirement is not guarded: %s", out)
	}

	bare := re.child()
	re.owned.bots[bare] = "AGM 專案裡的常駐工人"
	re.hide("supervisor_inbox")
	if out := re.retire(bare, "reconcile_agent_gone", RetireImplicit); out != RetireRefused || re.deleted(bare) {
		t.Fatalf("a refusal stands even when the inbox cannot be written: %s", out)
	}
	re.unhide("supervisor_inbox")
	if !strings.Contains(re.log.String(), "the inbox row could not be written") {
		t.Fatal(re.log.String())
	}
	if out := re.retire(bare, "reconcile_agent_gone", RetireImplicit); out != RetireRefused {
		t.Fatal(out)
	}
	if got := re.scalar("SELECT payload_json FROM supervisor_inbox WHERE bot_id=?", bare).(string); !strings.Contains(got, `"last_run":null`) || !strings.Contains(got, `"parent_bot_id":null`) {
		t.Fatal(got)
	}

	re.ownedErr = errors.New("db is locked")
	unknown := re.child()
	if out := re.retire(unknown, "reconcile_agent_gone", RetireImplicit); out != RetireUnreadable || re.deleted(unknown) {
		t.Fatalf("an unreadable ownership keeps the child: %s", out)
	}
	re.ownedErr = nil
	if out := re.retire(unknown, "reconcile_agent_gone", RetireImplicit); out != RetireRetired {
		t.Fatalf("someone else's child is retired: %s", out)
	}
}

func TestTheRecordSaysWhatHerdrAnsweredForTheLastRunsPane(t *testing.T) {
	re := newRetireEnv(t)
	session := ports.SessionID("test")
	for _, c := range []struct {
		name  string
		setup func(kid string)
		pane  string
		cause string
		asked int
	}{
		{"gone after an observed close", func(string) {}, "gone", "pane_closed", 1},
		{"still there", func(string) { re.herdr.panes["w1:p1"] = true }, "present", "agent_missing", 1},
		{"herdr could not answer", func(string) { re.herdr.err = errors.New("timeout") }, "unknown", "unconfirmed", 1},
		{"no pane id", func(kid string) { re.exec("UPDATE runs SET pane_id=NULL WHERE bot_id=?", kid) }, "unknown", "unconfirmed", 0},
		{"no session", func(string) { re.routes.session = nil }, "unknown", "unconfirmed", 0},
		{"no fence", func(string) { re.routes.fence = nil }, "unknown", "unconfirmed", 0},
		{"routes unreadable", func(string) { re.routes.err = errors.New("down") }, "unknown", "unconfirmed", 0},
	} {
		kid := re.child()
		re.exec("INSERT INTO runs (id, bot_id, state, pane_id, started_at, ended_at, exit_reason) VALUES (?,?,'exited','w0:p0',?,?,'pane gone')", "old-"+kid, kid, db.Now(), db.Now())
		re.exec("INSERT INTO runs (id, bot_id, state, pane_id, started_at, ended_at, exit_reason) VALUES (?,?,'exited','w1:p1',?,'2026-09-24T12:00:00.000Z','pane exited')", "run-"+kid, kid, db.Now())
		re.herdr.asked, re.herdr.err, re.herdr.panes = nil, nil, map[string]bool{}
		re.routes.session, re.routes.err = &session, nil
		re.routes.fence = &ports.HostFence{HostID: "local", Generation: 1}
		c.setup(kid)
		if out := re.retire(kid, "reconcile_run_already_ended", RetireImplicit); out != RetireRetired {
			t.Fatal(c.name, out)
		}
		p := re.payload(kid)
		if p["pane"] != c.pane || p["cause"] != c.cause || len(re.herdr.asked) != c.asked {
			t.Fatalf("%s: %v asked=%v", c.name, p, re.herdr.asked)
		}
		last := p["last_run"].(map[string]any)
		if last["id"] != "run-"+kid || last["state"] != "exited" || last["exit_reason"] != "pane exited" || last["ended_at"] != "2026-09-24T12:00:00.000Z" || len(last) != 5 {
			t.Fatalf("%s: the last run is the newest row: %v", c.name, last)
		}
		if c.asked == 1 && re.herdr.asked[0] != "test/w1:p1" {
			t.Fatalf("%s: %v", c.name, re.herdr.asked)
		}
		if c.name == "no pane id" && last["pane_id"] != nil {
			t.Fatal(last)
		}
	}
}

func TestAPersistedHoldOrGraceBlocksRetirement(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	block := func() *string {
		t.Helper()
		reason, err := re.c.RetirementBlock(context.Background(), kid)
		if err != nil {
			t.Fatal(err)
		}
		return reason
	}
	note := func(kind, body, at string) {
		re.exec("INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)", db.NewULID(), kid, kind, body, at)
	}
	if block() != nil {
		t.Fatal("nothing recorded, nothing blocks")
	}
	note("child_retirement_hold", "agent_name_taken: herdr refused to start `kid`; ownership is uncertain", "2026-01-01T00:00:01.000Z")
	note("child_retirement_hold", "someone else's", "2026-01-01T00:00:09.000Z")
	re.exec("UPDATE supervisor_notes SET supervisor_id='other' WHERE body='someone else''s'")
	if got := block(); got == nil || !strings.HasPrefix(*got, "agent_name_taken:") {
		t.Fatal(got)
	}
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireProtected || re.deleted(kid) {
		t.Fatalf("the hold is rechecked at the write boundary: %s", out)
	}
	note("child_retirement_hold", "cleared: a later in-pane restart succeeded", "2026-01-01T00:00:02.000Z")
	if block() != nil {
		t.Fatal("the newest hold is a clearing one")
	}
	future := db.IsoIn(600)
	note("child_retirement_grace", future, "2026-01-01T00:00:03.000Z")
	if got := block(); got == nil || *got != "child retirement grace period ends at "+future {
		t.Fatal(got)
	}
	note("child_retirement_grace", db.IsoIn(-1), "2026-01-01T00:00:04.000Z")
	if block() != nil {
		t.Fatal("an expired grace no longer blocks")
	}
	note("child_retirement_grace", strings.Replace(db.IsoIn(3600), ".", ".000", 1)[:19]+"+00:00", "2026-01-01T00:00:05.000Z")
	if block() == nil {
		t.Fatal("the grace is compared as an instant, not as a string")
	}
	var until string
	if err := re.store.Write(context.Background(), func(q db.CoreConn) error {
		var err error
		until, err = RecordRetirementGraceOn(context.Background(), q, "fresh")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := re.strings("SELECT kind || '|' || body || '|' || version FROM supervisor_notes WHERE supervisor_id='fresh'"); !slices.Equal(got, []string{"child_retirement_grace|" + until + "|1"}) || RestoreGraceSecs != 600 {
		t.Fatal(got)
	}
	if reason, err := re.c.RetirementBlock(context.Background(), "fresh"); err != nil || reason == nil {
		t.Fatal(reason, err)
	}
	re.hide("supervisor_notes")
	if _, err := re.c.RetirementBlock(context.Background(), kid); err == nil {
		t.Fatal("an unreadable guard table is an error, so the caller fails closed")
	}
}

func TestAGuardThatCannotBeRecheckedKeepsTheChild(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	re.c.beforeTx = func(string) { re.hide("supervisor_notes") }
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireUnreadable || re.deleted(kid) {
		t.Fatal(out)
	}
	re.unhide("supervisor_notes")
	if re.records(kid) != 0 || !strings.Contains(re.log.String(), "its retirement guard could not be rechecked") {
		t.Fatal(re.log.String())
	}
	re.c.beforeTx = func(string) { re.hide("projects") }
	if out := re.retire(kid, "reconcile_agent_gone", RetireImplicit); out != RetireUnreadable {
		t.Fatal(out)
	}
	re.unhide("projects")
	if re.deleted(kid) || re.records(kid) != 0 || !strings.Contains(re.log.String(), "its handoff could not be rechecked") {
		t.Fatal(re.log.String())
	}
	re.c.beforeTx = func(string) { re.hide("supervisor_notes") }
	if out := re.retire(kid, "promoted", RetireExplicit); out != RetireRetired {
		t.Fatalf("an explicit retirement does not recheck the guards: %s", out)
	}
	re.unhide("supervisor_notes")
}

func retireAt(t *testing.T, iso string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

func (re *retireEnv) earlierNotice(botID string, at time.Time) string {
	re.t.Helper()
	key := fmt.Sprintf("child_retire_refused:%s:seeded-%d", botID, at.Unix())
	stamp := at.Format(retireISOLayout)
	re.exec(`INSERT INTO supervisor_inbox (id, supervisor_id, event_key, bot_id, kind, payload_json, state, created_at, updated_at)
             VALUES (?, 'AGM', ?, ?, 'child_retire_refused', '{}', 'pending', ?, ?)`, db.NewULID(), key, botID, stamp, stamp)
	return key
}

func TestTwoRefusalsAMinuteApartShareOneNoticeAcrossTheHourBoundary(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	before, after := retireAt(t, "2026-09-24T12:59:30Z"), retireAt(t, "2026-09-24T13:00:10Z")
	if freshRetireNoticeKey(kid, before) == freshRetireNoticeKey(kid, after) {
		t.Fatal("the two instants must fall in different hour slots")
	}
	seeded := re.earlierNotice(kid, before)
	if got := re.c.noticeKey(context.Background(), kid, after); got != seeded {
		t.Fatalf("%s, want %s", got, seeded)
	}
}

func TestANoticeOlderThanTheWindowOpensANewOne(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	now := retireAt(t, "2026-09-24T13:00:00Z")
	edge := re.earlierNotice(kid, retireAt(t, "2026-09-24T12:00:00Z"))
	if got := re.c.noticeKey(context.Background(), kid, now); got != edge {
		t.Fatalf("exactly one hour ago is still the same notice: %s", got)
	}
	re.exec("UPDATE supervisor_inbox SET created_at = ? WHERE event_key = ?", "2026-09-24T11:59:59.000Z", edge)
	key := re.c.noticeKey(context.Background(), kid, now)
	if key == edge || key != freshRetireNoticeKey(kid, now) || key != fmt.Sprintf("child_retire_refused:%s:%d", kid, now.Unix()/3600) {
		t.Fatal(key)
	}
	re.earlierNotice(kid, retireAt(t, "2026-09-24T12:30:00Z"))
	newest := re.earlierNotice(kid, retireAt(t, "2026-09-24T12:45:00Z"))
	if got := re.c.noticeKey(context.Background(), kid, now); got != newest {
		t.Fatalf("the newest notice in the window is the anchor: %s", got)
	}
	if got := freshRetireNoticeKey("k", time.Unix(-1, 0)); got != "child_retire_refused:k:-1" {
		t.Fatalf("the slot is a floored division: %s", got)
	}
	if got := freshRetireNoticeKey("k", time.Unix(-3600, 0)); got != "child_retire_refused:k:-1" {
		t.Fatal(got)
	}
}

func TestAnotherChildsNoticeIsNotThisOnesAnchor(t *testing.T) {
	re := newRetireEnv(t)
	mine, theirs := re.child(), re.child()
	now := retireAt(t, "2026-09-24T13:00:10Z")
	seeded := re.earlierNotice(theirs, retireAt(t, "2026-09-24T12:59:30Z"))
	re.exec("INSERT INTO supervisor_inbox (id, supervisor_id, event_key, bot_id, kind, payload_json, state, created_at, updated_at) VALUES ('x','AGM','ops',?,'ops_alert','{}','pending',?,?)",
		mine, "2026-09-24T12:59:40.000Z", "2026-09-24T12:59:40.000Z")
	re.exec("INSERT INTO supervisor_inbox (id, supervisor_id, event_key, bot_id, kind, payload_json, state, created_at, updated_at) VALUES ('y','other','foreign',?,'child_retire_refused','{}','pending',?,?)",
		mine, "2026-09-24T12:59:50.000Z", "2026-09-24T12:59:50.000Z")
	if key := re.c.noticeKey(context.Background(), mine, now); key == seeded || key != freshRetireNoticeKey(mine, now) {
		t.Fatal(key)
	}
}

func TestAnUnreadableInboxOpensANewWindowInsteadOfLosingTheNotice(t *testing.T) {
	re := newRetireEnv(t)
	kid := re.child()
	now := retireAt(t, "2026-09-24T13:00:10Z")
	re.earlierNotice(kid, retireAt(t, "2026-09-24T12:59:30Z"))
	re.hide("supervisor_inbox")
	if key := re.c.noticeKey(context.Background(), kid, now); key != freshRetireNoticeKey(kid, now) {
		t.Fatal(key)
	}
	if !strings.Contains(re.log.String(), "cannot look for an earlier retire refusal") {
		t.Fatal(re.log.String())
	}
}

func TestAnIncompleteChildRetireFailsClosed(t *testing.T) {
	re := newRetireEnv(t)
	full := retireDeps(re)
	full.Log = nil
	if c, err := NewChildRetire(full); err != nil || c.log() != slog.Default() {
		t.Fatal(err)
	}
	for i, strip := range []func(*RetireDeps){
		func(d *RetireDeps) { d.Store = nil },
		func(d *RetireDeps) { d.Routes = nil },
		func(d *RetireDeps) { d.Herdr = nil },
		func(d *RetireDeps) { d.Owned = nil },
		func(d *RetireDeps) { d.Maintenance = nil },
		func(d *RetireDeps) { d.Drafts = nil },
		func(d *RetireDeps) { d.Events = nil },
		func(d *RetireDeps) { d.Clock = nil },
		func(d *RetireDeps) { d.BootID = nil },
		func(d *RetireDeps) { d.AfterRetired = nil },
	} {
		deps := retireDeps(re)
		strip(&deps)
		if c, err := NewChildRetire(deps); !errors.Is(err, ErrNotReady) || c != nil {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	var _ ChildRetirement = re.c
}

func TestChildRetireSQLMatchesTheRustCoreVerbatim(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	retire, safety := read("../../../../daemon/src/child_retire.rs"), read("../../../../crates/am-base/src/child_reconcile_safety.rs")
	rust := strings.NewReplacer("{role}", "%s", "{}", "%s", "{until}", "%s").Replace(retire + safety)
	for name, want := range map[string]string{
		"sqlRetireSoftDelete": sqlRetireSoftDelete, "sqlRetireStillHere": sqlRetireStillHere, "sqlRetireLastRunBrief": sqlRetireLastRunBrief,
		"sqlRetireNoticeKey": sqlRetireNoticeKey, "sqlRetireHold": sqlRetireHold, "sqlRetireGrace": sqlRetireGrace, "sqlRetireGraceInsert": sqlRetireGraceInsert,
		"msgRetireRefusedAction": msgRetireRefusedAction, "msgRetireGrace": msgRetireGrace,
		"RetireRecordKind": `"` + RetireRecordKind + `"`, "retireHoldCleared": `"` + retireHoldCleared + `"`,
		"observed close":      `&["` + retireObservedClose[0] + `", "` + retireObservedClose[1] + `"]`,
		"notice window":       fmt.Sprintf("NOTICE_WINDOW_SECS: i64 = %d;", retireNoticeWindow),
		"restore grace":       "RESTORE_GRACE_SECS: i64 = 10 * 60;",
		"fresh key":           `"child_retire_refused:{bot_id}:%s"`,
		"last run by rowid":   strings.TrimPrefix(sqlRetireLastRunID, "SELECT id"),
		"refused kind":        `"` + retireRefusedKind + `"`,
		"project_changed":     `"project_changed"`,
		"draft key":           `format!("bot:%s", bot.id)`,
		"hold kind":           `"` + retireHoldKind + `"`,
		"grace kind":          `"` + retireGraceKind + `"`,
		"implicit share gate": `!matches!(app.is_share_bot(&bot.id).await, Ok(false))`,
	} {
		if !strings.Contains(rust, want) {
			t.Errorf("%s is no longer in the Rust core: %q", name, want)
		}
	}
	for _, o := range []RetireOutcome{RetireRetired, RetireAlreadyGone, RetireRefused, RetireUnreadable, RetireHandedOff, RetireShareBot, RetireProtected} {
		if o == "" {
			t.Fatal("empty outcome")
		}
	}
	if RetireImplicit.String() != "implicit" || RetireExplicit.String() != "explicit" || !strings.Contains(retire, `if mode == Mode::Implicit { "implicit" } else { "explicit" }`) {
		t.Fatal("mode names")
	}
}
