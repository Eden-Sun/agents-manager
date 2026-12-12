package remotepurge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeExec struct {
	mu     sync.Mutex
	calls  []string
	fail   atomic.Bool
	failOn func(cmd string) error
}

func (e *fakeExec) PortMode() ports.Mode { return ports.ModeReplay }

func (e *fakeExec) Exec(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	if e.fail.Load() {
		return ports.ExecResult{}, errors.New("ssh: connect to host: Connection refused")
	}
	e.mu.Lock()
	e.calls = append(e.calls, cmd)
	failOn := e.failOn
	e.mu.Unlock()
	if failOn != nil {
		if err := failOn(cmd); err != nil {
			return ports.ExecResult{}, err
		}
	}
	return ports.ExecResult{Stdout: "AM_TRASHED\n"}, nil
}

func (e *fakeExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("not used")
}

func (e *fakeExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

type fakeHosts struct {
	mu        sync.Mutex
	known     map[string]bool
	shared    map[string]bool
	connected []string
}

func (h *fakeHosts) IsSharedHost(_ context.Context, host ports.HostID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shared[host]
}

func (h *fakeHosts) ConnectedRemoteHosts(context.Context) []ports.HostID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.connected)
}

func (h *fakeHosts) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.known[host] {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (h *fakeHosts) Home(context.Context, ports.HostFence) (string, error) { return "/home/x", nil }

type fakeGC struct {
	mu    sync.Mutex
	hosts []string
}

func (g *fakeGC) GCHost(_ context.Context, host ports.HostID) {
	g.mu.Lock()
	g.hosts = append(g.hosts, host)
	g.mu.Unlock()
}

type trash struct {
	store *db.CoreStore
}

func (trash) MoveIn(context.Context, ports.BotID, stop.TrashKind, string) (string, bool, error) {
	return "", false, nil
}
func (trash) AttachmentsDir(bot ports.BotID) string                     { return "/data/attachments/" + bot }
func (trash) BotDir(bot ports.BotID) (string, error)                    { return "/data/bots/" + bot, nil }
func (trash) HandedOffTo(context.Context, ports.BotID) (*string, error) { return nil, nil }
func (trash) ValidateWorkspace(context.Context, string) (string, bool)  { return "", false }
func (trash) GC(context.Context)                                        {}
func (trash) IsSharedHost(context.Context, ports.HostID) bool           { return false }
func (t trash) RecordRemotePurge(ctx context.Context, bot ports.BotID, host ports.HostID, ok bool, reason string) {
	Record(ctx, t.store, bot, host, ok, reason)
}

type remote struct {
	t       *testing.T
	ctx     context.Context
	host    string
	project string
	store   *db.CoreStore
	raw     *sql.DB
	locks   *appstate.BotLocks
	exec    *fakeExec
	hosts   *fakeHosts
	gc      *fakeGC
	s       *Sweeper
}

func newRemote(t *testing.T, host string) *remote {
	t.Helper()
	return newRemoteForInstance(t, host, "")
}

func newRemoteForInstance(t *testing.T, host, instance string) *remote {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	r := &remote{
		t: t, ctx: context.Background(), host: host, project: "p", store: store, raw: raw,
		locks: appstate.NewBotLocks(), exec: &fakeExec{},
		hosts: &fakeHosts{known: map[string]bool{host: true}, shared: map[string]bool{}, connected: []string{host}},
		gc:    &fakeGC{},
	}
	purger := &stop.Purger{
		Store: store, Trash: trash{store: store}, Remote: r.hosts, Exec: r.exec,
		Clock: portstest.NewFakeClock(1791115200000), Instance: instance,
	}
	r.s = New(Deps{Store: store, Locks: r.locks, Hosts: r.hosts, Trash: r.gc, Purger: purger, Clock: portstest.NewFakeClock(1791115200000)})
	r.exec_("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/p','p',?,?)", host, db.Now())
	return r
}

func (r *remote) exec_(stmt string, args ...any) {
	r.t.Helper()
	if err := r.store.Write(r.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(r.ctx, stmt, args...)
		return err
	}); err != nil {
		r.t.Fatalf("%s: %v", stmt, err)
	}
}

func (r *remote) secondHost(host string) string {
	r.t.Helper()
	r.hosts.mu.Lock()
	r.hosts.known[host] = true
	r.hosts.connected = append(r.hosts.connected, host)
	r.hosts.mu.Unlock()
	pid := "p-" + host
	r.exec_("INSERT INTO projects (id,path,label,host,created_at) VALUES (?,?,?,?,?)", pid, "/p-"+host, host, host, db.Now())
	return pid
}

func (r *remote) liveBot(project, name string) string {
	r.t.Helper()
	id := db.NewULID()
	r.exec_("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES (?,?,?,'claude','[]',0,1,'tok',?)", id, project, name, db.Now())
	return id
}

func (r *remote) deletedBot(name string) string {
	r.t.Helper()
	id := r.liveBot(r.project, name)
	r.exec_("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), id)
	return id
}

func (r *remote) moveProject(host string) {
	r.t.Helper()
	r.exec_("UPDATE projects SET host = ? WHERE id = ?", host, r.project)
}

func (r *remote) removed(id string) int {
	r.exec.mu.Lock()
	defer r.exec.mu.Unlock()
	n := 0
	for _, s := range r.exec.calls {
		if strings.Contains(s, "NAME=") && strings.Contains(s, id) {
			n++
		}
	}
	return n
}

type purgeRow struct {
	purgedAt  *string
	attempts  int64
	lastError *string
}

func (r *remote) row(id string) *purgeRow {
	r.t.Helper()
	return r.rowOn(id, r.host)
}

func (r *remote) rowOn(id, host string) *purgeRow {
	r.t.Helper()
	var out *purgeRow
	if err := r.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(r.ctx, "SELECT purged_at, attempts, last_error FROM remote_bot_dir_purges WHERE bot_id = ? AND host = ?", id, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			out = &purgeRow{}
			if err := rows.Scan(&out.purgedAt, &out.attempts, &out.lastError); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	return out
}

type hostRow struct {
	host     string
	purgedAt *string
}

func (r *remote) rows(id string) []hostRow {
	r.t.Helper()
	var out []hostRow
	if err := r.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(r.ctx, "SELECT host, purged_at FROM remote_bot_dir_purges WHERE bot_id = ?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h hostRow
			if err := rows.Scan(&h.host, &h.purgedAt); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *remote) pending(host string, dueOnly bool) []string {
	r.t.Helper()
	var ids []string
	if err := r.store.Read(func(q db.CoreConn) (err error) {
		ids, err = Pending(r.ctx, q, host, dueOnly)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *remote) rename(from, to string) {
	r.t.Helper()
	if _, err := r.raw.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
		r.t.Fatal(err)
	}
}

func (r *remote) sweep(host string) [2]int {
	p, k := r.s.Sweep(r.ctx, host)
	return [2]int{p, k}
}

func (r *remote) sweepDue(host string) [2]int {
	p, k := r.s.SweepDue(r.ctx, host)
	return [2]int{p, k}
}

func want(t *testing.T, got [2]int, purged, kept int, why string) {
	t.Helper()
	if got != [2]int{purged, kept} {
		t.Fatalf("%s: got %v want (%d, %d)", why, got, purged, kept)
	}
}

func TestADeleteThatCommittedBeforeThePurgeRanIsPurgedOnTheNextSweep(t *testing.T) {
	r := newRemote(t, "purgehost-a")
	id := r.deletedBot("alfa")
	if r.removed(id) != 0 {
		t.Fatal("前提：還沒 purge")
	}
	want(t, r.sweep(r.host), 1, 0, "first sweep")
	if r.removed(id) != 1 {
		t.Fatal("removed once")
	}
	if r.row(id).purgedAt == nil {
		t.Fatal("記下已清掉")
	}
	want(t, r.sweep(r.host), 0, 0, "second sweep")
	if r.removed(id) != 1 {
		t.Fatal("已清掉的不再 ssh 一次")
	}
}

func TestRemotePurgeUsesTheInstanceRootForBothBotAndTrash(t *testing.T) {
	for _, tc := range []struct {
		name, instance, root string
	}{
		{"default", "", "/home/x/.config/agents-manager"},
		{"named", "test-instance", "/home/x/.config/agents-manager/instances/test-instance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRemoteForInstance(t, "purgehost", tc.instance)
			id := r.deletedBot("alfa")
			want(t, r.sweep(r.host), 1, 0, "purge")
			r.exec.mu.Lock()
			defer r.exec.mu.Unlock()
			if len(r.exec.calls) != 1 {
				t.Fatalf("remote calls = %d, want 1", len(r.exec.calls))
			}
			script := r.exec.calls[0]
			for _, line := range []string{"D='" + tc.root + "/bots/" + id + "'\n", "T='" + tc.root + "/bots-trash'\n"} {
				if !strings.Contains("\n"+script, "\n"+line) {
					t.Errorf("script lacks assignment %q", line)
				}
			}
		})
	}
}

func TestEveryDeletedBotOfARemoteProjectIsPurgedAndLiveOnesAreNot(t *testing.T) {
	r := newRemote(t, "purgehost-b")
	ids := []string{r.deletedBot("alfa"), r.deletedBot("bravo"), r.deletedBot("charlie")}
	live := r.liveBot(r.project, "live")
	want(t, r.sweep(r.host), 3, 0, "sweep")
	for _, id := range ids {
		if r.removed(id) != 1 {
			t.Fatalf("%s not removed once", id)
		}
	}
	if r.removed(live) != 0 {
		t.Fatal("沒刪的 bot 不動")
	}
}

func TestAFailedPurgeStaysOwedAndIsRetriedAfterTheHostRecovers(t *testing.T) {
	r := newRemote(t, "purgehost-c")
	id := r.deletedBot("alfa")
	r.exec.fail.Store(true)
	want(t, r.sweep(r.host), 0, 1, "host down")
	row := r.row(id)
	if row.purgedAt != nil || row.attempts != 1 || row.lastError == nil || !strings.Contains(*row.lastError, "Connection refused") {
		t.Fatalf("欠著且看得到原因: %+v", row)
	}
	r.exec.fail.Store(false)
	want(t, r.sweep(r.host), 1, 0, "host back")
	if r.removed(id) != 1 || r.row(id).purgedAt == nil {
		t.Fatal("purged after recovery")
	}
}

func TestAnUnreadableDBKeepsTheDebtAndRemovesNothing(t *testing.T) {
	r := newRemote(t, "purgehost-d")
	id := r.deletedBot("alfa")
	r.rename("bots", "bots_unreadable")
	want(t, r.sweep(r.host), 0, 0, "unreadable")
	if r.removed(id) != 0 {
		t.Fatal("nothing removed")
	}
	r.rename("bots_unreadable", "bots")
	want(t, r.sweep(r.host), 1, 0, "readable")
	if r.removed(id) != 1 {
		t.Fatal("removed once readable")
	}
}

func TestALiveOrUnreadableRunIsNeverPurged(t *testing.T) {
	r := newRemote(t, "purgehost-e")
	id := r.deletedBot("alfa")
	r.exec_("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('run1',?,'running','idle',?)", id, db.Now())
	want(t, r.sweep(r.host), 0, 1, "live run")
	if r.removed(id) != 0 {
		t.Fatal("run 還活著")
	}
	if row := r.row(id); row.lastError == nil || *row.lastError != "run_still_active" || row.purgedAt != nil {
		t.Fatalf("live run is recorded as still owed: %+v", row)
	}
	r.rename("runs", "runs_unreadable")
	want(t, r.sweep(r.host), 0, 1, "unreadable run")
	if r.removed(id) != 0 {
		t.Fatal("讀不到 run")
	}
	r.rename("runs_unreadable", "runs")
	r.exec_("UPDATE runs SET state='exited', ended_at=? WHERE id='run1'", db.Now())
	want(t, r.sweep(r.host), 1, 0, "run ended")
	if r.removed(id) != 1 {
		t.Fatal("removed after the run ended")
	}
}

func TestABotRestoredWhileTheSweepIsRunningKeepsItsDirectoryAndItsDebt(t *testing.T) {
	r := newRemote(t, "purgehost-restore")
	id := r.deletedBot("alfa")
	r.exec_("UPDATE bots SET managed_by = 'child' WHERE id = ?", id)
	r.s.afterPending = func(host string) {
		if host == r.host {
			r.exec_("UPDATE bots SET deleted_at = NULL WHERE id = ?", id)
		}
	}
	want(t, r.sweep(r.host), 0, 0, "還原掉的那顆既沒清也不算欠著")
	r.exec.mu.Lock()
	for _, s := range r.exec.calls {
		if strings.Contains(s, "AM_TRASHED") && strings.Contains(s, id) {
			t.Error("沒有任何一次「搬進回收區」下在這顆身上")
		}
	}
	r.exec.mu.Unlock()
	var deleted *string
	if err := r.store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](r.ctx, q, id)
		if b != nil {
			deleted = b.DeletedAt
		}
		return err
	}); err != nil || deleted != nil {
		t.Fatalf("它是活的: %v %v", deleted, err)
	}
	if row := r.row(id); row == nil || row.purgedAt != nil {
		t.Fatalf("刪除當下記的欠債還在、沒有被標成已清: %+v", row)
	}
}

func TestAProjectHandedOffAfterPendingIsNotPurged(t *testing.T) {
	r := newRemote(t, "purgehost-handoff-late")
	id := r.deletedBot("alfa")
	r.s.afterPending = func(host string) {
		if host == r.host {
			r.exec_("UPDATE projects SET handed_off_to='mac' WHERE id=?", r.project)
		}
	}
	want(t, r.sweep(r.host), 0, 1, "移交後保留欠款，不能當成已清理")
	if r.removed(id) != 0 {
		t.Fatal("沒有對移交專案執行遠端刪除")
	}
	if r.row(id).purgedAt != nil {
		t.Fatal("沒有寫入清理成功標記")
	}
	r.s.afterPending = nil
	r.exec_("UPDATE projects SET handed_off_to=NULL WHERE id=?", r.project)
	if !slices.Contains(r.pending(r.host, false), id) {
		t.Fatal("收回移交後仍會重新列入清理")
	}
}

func TestTheSweepNeverTouchesAnotherHostsBotsOrFallsBackToLocal(t *testing.T) {
	r := newRemote(t, "purgehost-f")
	other := newRemote(t, "elsewhere")
	other.moveProject(LocalHost)
	local := other.deletedBot("alfa")
	want(t, other.sweep("purgehost-f"), 0, 0, "這個 app 沒有專案在那台")
	want(t, other.sweep(LocalHost), 0, 0, "本機不歸這裡")
	if other.removed(local) != 0 || len(r.exec.calls) != 0 || len(other.exec.calls) != 0 {
		t.Fatal("nothing moved")
	}
	if len(other.gc.hosts) != 1 || other.gc.hosts[0] != "purgehost-f" {
		t.Fatalf("local is never garbage collected: %v", other.gc.hosts)
	}
}

func TestABotLockThatStaysHeldDoesNotStallOtherHosts(t *testing.T) {
	h1 := newRemote(t, "aa-purge-lock-stuck")
	stuck := h1.deletedBot("stuck")
	h2 := h1.secondHost("zz-purge-lock-ok")
	other := h1.liveBot(h2, "other")
	h1.exec_("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), other)
	held, err := h1.locks.LockBot(h1.ctx, stuck)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	done := make(chan struct{})
	go func() {
		h1.s.SweepConnectedHosts(h1.ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("一輪掃描不能等一顆被握住的鎖")
	}
	if h1.removed(other) != 1 {
		t.Fatal("另一台主機的那顆照常清掉")
	}
	if h1.removed(stuck) != 0 {
		t.Fatal("拿不到鎖的那顆這一輪不動")
	}
	if !slices.Contains(h1.pending(h1.host, false), stuck) {
		t.Fatal("仍欠著，下一輪再來")
	}
}

func TestAPermanentlyFailingHeadOfLineDoesNotStarveTheRest(t *testing.T) {
	r := newRemote(t, "purgehost-starve")
	var ids []string
	for i := range 101 {
		ids = append(ids, r.deletedBot(fmt.Sprintf("bot%03d", i)))
	}
	first := r.pending(r.host, true)
	if len(first) != 100 {
		t.Fatalf("前提：一輪最多 100 顆: %d", len(first))
	}
	var lone string
	for _, id := range ids {
		if !slices.Contains(first, id) {
			lone = id
		}
	}
	r.exec.failOn = func(cmd string) error {
		if strings.Contains(cmd, "bots-trash") {
			for _, id := range first {
				if strings.Contains(cmd, id) {
					return errors.New("Permission denied")
				}
			}
		}
		return nil
	}
	want(t, r.sweepDue(r.host), 0, 100, "第一輪：前 100 顆都失敗、欠著")
	want(t, r.sweepDue(r.host), 1, 0, "第二輪：失敗的還在退避，第 101 顆要排得到、清掉")
	if r.removed(lone) != 1 {
		t.Fatal("第 101 顆的目錄被搬進回收區")
	}
}

func TestAnOwedBotStaysOwedToItsOldHostAfterItsProjectMoves(t *testing.T) {
	r := newRemote(t, "purgehost-move-a")
	newHost := "zz-purgehost-move-b"
	r.secondHost(newHost)
	id := r.deletedBot("alfa")
	r.moveProject(newHost)
	row := r.row(id)
	if row == nil || row.purgedAt != nil || row.attempts != 0 {
		t.Fatalf("欠著、還沒試過: %+v", row)
	}
	if !slices.Contains(r.pending(r.host, false), id) {
		t.Fatal("舊主機還欠著它")
	}
	if slices.Contains(r.pending(newHost, false), id) {
		t.Fatal("新主機不碰舊主機的債")
	}
	want(t, r.sweep(newHost), 0, 0, "新主機的掃描不搬它")
	if r.removed(id) != 0 {
		t.Fatal("not moved by the new host")
	}
	want(t, r.sweep(r.host), 1, 0, "舊主機連回來就清掉")
	if r.removed(id) != 1 {
		t.Fatal("moved by the old host")
	}
}

func TestMovingAProjectBackAndForthNeitherDuplicatesNorResetsTheDebt(t *testing.T) {
	r := newRemote(t, "purgehost-move-c")
	other := "zz-purgehost-move-d"
	r.secondHost(other)
	done := r.deletedBot("done")
	want(t, r.sweep(r.host), 1, 0, "done")
	owed := r.deletedBot("owed")
	r.exec.fail.Store(true)
	want(t, r.sweep(r.host), 0, 1, "owed 失敗、欠著")
	r.exec.fail.Store(false)
	for _, host := range []string{other, r.host, other, r.host, other} {
		r.moveProject(host)
	}
	owedRows := r.rows(owed)
	if len(owedRows) != 1 {
		t.Fatalf("不重複寫: %+v", owedRows)
	}
	if owedRows[0].host != r.host || owedRows[0].purgedAt != nil {
		t.Fatalf("義務還在最初的舊主機上: %+v", owedRows)
	}
	doneRows := r.rows(done)
	if len(doneRows) != 1 || doneRows[0].purgedAt == nil || doneRows[0].host != r.host {
		t.Fatalf("已清掉的記號不被搬家改回欠著: %+v", doneRows)
	}
	Record(r.ctx, r.store, owed, other, true, "")
	if r.row(owed).purgedAt != nil {
		t.Fatal("新主機的成功不算舊主機的債")
	}
}

func TestDeletingAProjectKeepsTheOwedRowOnTheHostItsBotWasDeletedOn(t *testing.T) {
	r := newRemote(t, "purgehost-del-e")
	id := r.deletedBot("alfa")
	before := r.rows(id)
	if len(before) != 1 || before[0].host != r.host || before[0].purgedAt != nil {
		t.Fatalf("刪 bot 的當下就記了: %+v", before)
	}
	r.exec_("UPDATE projects SET deleted_at = ? WHERE id = ?", db.Now(), r.project)
	if after := r.rows(id); !slices.Equal(after, before) {
		t.Fatalf("after = %+v", after)
	}
}

func TestAMoveSplitsTheOwedBotsByTheHostTheyWereDeletedOn(t *testing.T) {
	r := newRemote(t, "purgehost-split-a")
	newHost := "zz-purgehost-split-b"
	r.secondHost(newHost)
	alfa := r.deletedBot("alfa")
	r.moveProject(newHost)
	bravo := r.deletedBot("bravo")
	old, now := r.pending(r.host, false), r.pending(newHost, false)
	if !slices.Contains(old, alfa) || slices.Contains(old, bravo) {
		t.Fatalf("舊主機只歸刪除當時在它上面的：%v", old)
	}
	if !slices.Contains(now, bravo) || slices.Contains(now, alfa) {
		t.Fatalf("新主機只歸搬過去之後才刪的：%v", now)
	}
	want(t, r.sweep(newHost), 1, 0, "新主機清自己的")
	if r.removed(bravo) != 1 || r.removed(alfa) != 0 {
		t.Fatal("new host moved only bravo")
	}
	want(t, r.sweep(r.host), 1, 0, "舊主機清自己的")
	if r.removed(alfa) != 1 {
		t.Fatal("old host moved alfa")
	}
}

func TestABotDeletedOnTheLocalHostOwesNoRemoteAfterItsProjectMoves(t *testing.T) {
	r := newRemote(t, "purgehost-local-then-move")
	r.moveProject(LocalHost)
	id := r.deletedBot("alfa")
	if row := r.rowOn(id, LocalHost); row == nil || row.purgedAt == nil {
		t.Fatalf("本機的刪除直接標已清：%+v", row)
	}
	r.moveProject(r.host)
	if slices.Contains(r.pending(r.host, false), id) {
		t.Fatal("搬到遠端不接手本機的刪除")
	}
	want(t, r.sweep(r.host), 0, 0, "sweep")
	if r.removed(id) != 0 {
		t.Fatal("nothing moved")
	}
}

func TestDeletingABotAgainOnTheSameHostOwesItAgain(t *testing.T) {
	r := newRemote(t, "purgehost-again")
	id := r.deletedBot("alfa")
	want(t, r.sweep(r.host), 1, 0, "first")
	r.exec_("UPDATE bots SET deleted_at = NULL WHERE id = ?", id)
	want(t, r.sweep(r.host), 0, 0, "活著的不動")
	r.exec_("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), id)
	if r.row(id).purgedAt != nil {
		t.Fatal("再刪一次＝重新欠著")
	}
	want(t, r.sweep(r.host), 1, 0, "second")
	if r.removed(id) != 2 {
		t.Fatal("moved twice")
	}
}

func TestABotRevivedUnderAnotherHostKeepsTheOldRowInEitherOrder(t *testing.T) {
	for _, moveFirst := range []bool{true, false} {
		tag := "later"
		if moveFirst {
			tag = "first"
		}
		t.Run(tag, func(t *testing.T) {
			r := newRemote(t, "purgehost-revive-"+tag)
			newHost := "zz-purgehost-revive-" + tag
			r.secondHost(newHost)
			id := r.deletedBot("alfa")
			revive := func() { r.exec_("UPDATE bots SET deleted_at = NULL WHERE id = ?", id) }
			if moveFirst {
				r.moveProject(newHost)
				revive()
			} else {
				revive()
				r.moveProject(newHost)
			}
			if r.row(id).purgedAt != nil {
				t.Fatal("舊主機那列還在、未清")
			}
			if len(r.pending(newHost, false)) != 0 {
				t.Fatal("活著的不歸任何主機")
			}
			want(t, r.sweep(newHost), 0, 0, "new host")
			want(t, r.sweep(r.host), 0, 0, "不因為復活去清活著的 bot")
			if r.removed(id) != 0 {
				t.Fatal("nothing moved")
			}
			r.exec_("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), id)
			if !slices.Contains(r.pending(newHost, false), id) {
				t.Fatal("新主機欠著")
			}
			if !slices.Contains(r.pending(r.host, false), id) {
				t.Fatal("舊主機也還欠著")
			}
			want(t, r.sweep(newHost), 1, 0, "new host purges")
			want(t, r.sweep(r.host), 1, 0, "old host purges")
			if r.removed(id) != 2 {
				t.Fatal("兩台各清一次")
			}
		})
	}
}

func TestAHandedOffProjectDoesNotOccupyTheSweepSlots(t *testing.T) {
	r := newRemote(t, "purgehost-handoff")
	r.exec_("INSERT INTO projects (id,path,label,host,created_at,handed_off_to) VALUES ('handed','/handed','handed',?,?,'mac')", r.host, db.Now())
	insert := func(project, id string) {
		r.exec_("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,managed_by,created_at) VALUES (?,?,?,'claude','[]',0,1,'tok','user',?)", id, project, id, db.Now())
		r.exec_("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), id)
	}
	for i := range 101 {
		insert("handed", fmt.Sprintf("a%03d", i))
	}
	insert(r.project, "z1")
	if got := r.pending(r.host, true); !slices.Equal(got, []string{"z1"}) {
		t.Fatalf("移交出去的專案的已刪 bot 不能佔名額: %v", got)
	}
	r.exec_("UPDATE projects SET handed_off_to = NULL WHERE id = 'handed'")
	if got := r.pending(r.host, true); len(got) != 100 {
		t.Fatalf("收回移交之後照常列出（一輪最多 100）: %d", len(got))
	}
}

func TestASharedHostIsLeftAloneAndTrashIsCollectedFirst(t *testing.T) {
	r := newRemote(t, "purgehost-shared")
	id := r.deletedBot("alfa")
	r.hosts.shared[r.host] = true
	want(t, r.sweep(r.host), 0, 0, "shared")
	if r.removed(id) != 0 || len(r.gc.hosts) != 0 {
		t.Fatal("a shared-session host is left alone, trash included")
	}
	r.hosts.shared[r.host] = false
	want(t, r.sweep(r.host), 1, 0, "not shared")
	if len(r.gc.hosts) != 1 || r.gc.hosts[0] != r.host {
		t.Fatalf("trash gc runs once per sweep before purging: %v", r.gc.hosts)
	}
}

func TestTheConnectedSweepSkipsLocalAndEveryHostRunsOnce(t *testing.T) {
	r := newRemote(t, "purgehost-g")
	r.secondHost("purgehost-h")
	r.hosts.connected = append(r.hosts.connected, LocalHost)
	r.s.SweepConnectedHosts(r.ctx)
	slices.Sort(r.gc.hosts)
	if !slices.Equal(r.gc.hosts, []string{"purgehost-g", "purgehost-h"}) {
		t.Fatalf("every connected remote host is swept once: %v", r.gc.hosts)
	}
}

func TestThePollerWaitsFiveMinutesAndLeavesOnShutdown(t *testing.T) {
	r := newRemote(t, "purgehost-poll")
	clock := portstest.NewFakeClock(1791115200000)
	r.s.d.Clock = clock
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		r.s.Run(ctx)
		close(done)
	}()
	clock.BlockUntilWaiters(1)
	clock.Advance(PollEvery - time.Millisecond)
	clock.BlockUntilWaiters(1)
	r.gc.mu.Lock()
	early := len(r.gc.hosts)
	r.gc.mu.Unlock()
	if early != 0 {
		t.Fatal("nothing before the first five minutes")
	}
	clock.AdvanceWithWaiters(time.Millisecond, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the poller must leave on shutdown")
	}
	if len(r.gc.hosts) != 1 {
		t.Fatalf("one pass after five minutes: %v", r.gc.hosts)
	}
}

func TestSQLIsVerbatim(t *testing.T) {
	base := read(t, "../../../../crates/am-base/src/remote_purge.rs")
	for name, s := range map[string]string{"sqlPending": sqlPending, "sqlRecordOK": sqlRecordOK, "sqlRecordFailed": sqlRecordFailed} {
		if !strings.Contains(base, `"`+s+`"`) {
			t.Errorf("%s drifted from remote_purge.rs", name)
		}
	}
	for _, lit := range []string{
		`pub const POLL_EVERY: Duration = Duration::from_secs(5 * 60);`,
		`const PER_SWEEP: i64 = 100;`,
		`.bind(error.unwrap_or("` + defaultPurgeError + `"))`,
		`.bind(crate::db::iso_in(POLL_EVERY.as_secs() as i64))`,
		`.bind(due_only as i64)
    .bind(crate::db::now())
    .bind(PER_SWEEP)`,
	} {
		if !strings.Contains(base, lit) {
			t.Errorf("remote_purge.rs drifted: %s", lit)
		}
	}
	runner := read(t, "../../../../daemon/src/runners/remote_purge.rs")
	for _, lit := range []string{
		`if host == crate::config::LOCAL_HOST {
        return (0, 0);
    }
    if crate::shared_host::is_shared(app, host).await {`,
		`crate::runners::remote_trash::gc_host(app, host).await;
    let ids = match crate::remote_purge::pending(&app.db, host, due_only).await {`,
		`let Ok(_guard) = app.bot_lock(&id).await.try_lock_owned() else {`,
		`Ok(Some(b)) if b.deleted_at.is_none() => {`,
		`Ok(Some(p)) if p.handed_off_to.is_none() => {}`,
		`crate::remote_purge::record(app, &id, host, false, Some("` + runStillActive + `")).await;`,
		`if crate::lifecycle::purge_bot_dir(app, &id, host).await {`,
		`crate::background_loop::spawn_periodic(&app, "remote purge poller", POLL_EVERY, POLL_EVERY, |app| async move {`,
		`if !conn.is_local() && conn.is_connected() {`,
	} {
		if !strings.Contains(runner, lit) {
			t.Errorf("runners/remote_purge.rs drifted: %s", lit)
		}
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
