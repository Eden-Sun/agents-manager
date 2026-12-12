package deploynow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const testNow = "2026-12-05T05:00:00Z"

var testClock = time.Date(2026, 12, 5, 5, 0, 0, 0, time.UTC)

type fakeCommit struct {
	parent  string
	subject string
	files   []string
	depth   int
}

type fakeGit struct {
	commits map[string]fakeCommit
	refs    map[string]string
	calls   []string
}

func newFakeGit() *fakeGit {
	return &fakeGit{commits: map[string]fakeCommit{}, refs: map[string]string{}}
}

func (g *fakeGit) commit(parent, subject string, files ...string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%s|%d", parent, subject, len(g.commits)))
	sha := hex.EncodeToString(sum[:20])
	depth := 0
	if p, ok := g.commits[parent]; ok {
		depth = p.depth + 1
	}
	g.commits[sha] = fakeCommit{parent: parent, subject: subject, files: files, depth: depth}
	return sha
}

func (g *fakeGit) ancestors(sha string) map[string]bool {
	set := map[string]bool{}
	for s := sha; ; {
		c, ok := g.commits[s]
		if !ok || set[s] {
			return set
		}
		set[s] = true
		s = c.parent
	}
}

func (g *fakeGit) between(from, to string) []string {
	base := g.ancestors(from)
	var out []string
	for sha := range g.ancestors(to) {
		if !base[sha] {
			out = append(out, sha)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return g.commits[b].depth - g.commits[a].depth })
	return out
}

func (g *fakeGit) resolve(rev string) (string, bool) {
	if sha, ok := g.refs[rev]; ok {
		return sha, true
	}
	if _, ok := g.commits[rev]; ok {
		return rev, true
	}
	var hits []string
	for sha := range g.commits {
		if rev != "" && strings.HasPrefix(sha, rev) {
			hits = append(hits, sha)
		}
	}
	if len(hits) == 1 {
		return hits[0], true
	}
	return "", false
}

func touches(files, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, f := range files {
		for _, p := range paths {
			if f == p || strings.HasPrefix(f, p+"/") {
				return true
			}
		}
	}
	return false
}

func okOutput(stdout string) Output { return Output{Stdout: []byte(stdout), Exited: true} }

func exitOutput(code int) Output { return Output{Code: code, Exited: true} }

func (g *fakeGit) Run(_ context.Context, _ string, args ...string) (Output, error) {
	g.calls = append(g.calls, strings.Join(args, " "))
	switch args[0] {
	case "fetch":
		return okOutput(""), nil
	case "rev-parse":
		sha, found := g.resolve(strings.TrimSuffix(args[len(args)-1], "^{commit}"))
		if !found {
			return exitOutput(1), nil
		}
		return okOutput(sha + "\n"), nil
	case "rev-list":
		from, to, _ := strings.Cut(args[2], "..")
		var paths []string
		if len(args) > 4 {
			paths = args[4:]
		}
		n := 0
		for _, sha := range g.between(from, to) {
			if touches(g.commits[sha].files, paths) {
				n++
			}
		}
		return okOutput(fmt.Sprintf("%d\n", n)), nil
	case "diff":
		var paths []string
		if len(args) > 5 {
			paths = args[5:]
		}
		for _, sha := range g.between(args[2], args[3]) {
			if touches(g.commits[sha].files, paths) {
				return exitOutput(1), nil
			}
		}
		return exitOutput(0), nil
	case "log":
		from, to, _ := strings.Cut(args[len(args)-1], "..")
		var lines []string
		for _, sha := range g.between(from, to) {
			lines = append(lines, sha[:7]+"\x1f"+g.commits[sha].subject)
		}
		return okOutput(strings.Join(lines, "\n")), nil
	case "merge-base":
		if g.ancestors(args[3])[args[2]] {
			return okOutput(""), nil
		}
		return exitOutput(1), nil
	}
	return Output{}, fmt.Errorf("fakeGit: unexpected git %s", strings.Join(args, " "))
}

type fakeKick struct {
	calls int
	err   error
}

func (k *fakeKick) Kick(context.Context) error {
	k.calls++
	return k.err
}

type syncSpawner struct{ names []string }

func (s *syncSpawner) Go(ctx context.Context, name string, fn func(context.Context)) {
	s.names = append(s.names, name)
	fn(ctx)
}

func shadowStore(t *testing.T) *db.CoreStore {
	t.Helper()
	liveDir, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	data, err := os.ReadFile(db.Path(liveDir))
	if err != nil {
		t.Fatal(err)
	}
	shadowPath := filepath.Join(t.TempDir(), "shadow.sqlite3")
	if err := os.WriteFile(shadowPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, liveDir)
	if err != nil {
		t.Fatalf("OpenShadowRW: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type fixture struct {
	git      *fakeGit
	kick     *fakeKick
	spawn    *syncSpawner
	svc      *Service
	store    *db.CoreStore
	repo     string
	agm      string
	dataDir  string
	live     string
	docsOnly string
	code     string
	head     string
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Cleanup(db.SetNowFunc(func() time.Time { return testClock }))
	g := newFakeGit()
	live := g.commit("", "live", "godaemon/src/a.go")
	docsOnly := g.commit(live, "docs one", "docs/x.md")
	code := g.commit(docsOnly, "fix the daemon", "godaemon/src/a.go")
	head := g.commit(code, "docs two", "docs/y.md")
	g.refs["origin/main"] = head

	repo := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	must(t, os.MkdirAll(filepath.Join(repo, "godaemon"), 0o755))
	must(t, os.WriteFile(filepath.Join(repo, "godaemon", "go.mod"), []byte("module test\n"), 0o644))
	dataDir := t.TempDir()
	agm := AgmDir(dataDir)
	must(t, os.MkdirAll(filepath.Join(agm, "bin"), 0o755))
	must(t, os.WriteFile(filepath.Join(agm, KickScript), []byte("#!/bin/bash\n# reads "+RequestFile+"\n"), 0o755))

	st := shadowStore(t)
	kick := &fakeKick{}
	spawn := &syncSpawner{}
	svc := &Service{
		Store:   st,
		Git:     g,
		Actions: LiveActions{Git: g, Scheduler: kick},
		FS:      localfs.New(),
		Spawner: spawn,
		Safety: func(context.Context) (map[string]any, error) {
			return map[string]any{"working": []any{}}, nil
		},
		Emit:    func(string, map[string]any) {},
		Exe:     func() string { return filepath.Join(repo, "godaemon", "agents-managerd") },
		DataDir: dataDir,
		LiveSHA: live[:8],
	}
	return &fixture{git: g, kick: kick, spawn: spawn, svc: svc, store: st, repo: repo, agm: agm, dataDir: dataDir,
		live: live, docsOnly: docsOnly, code: code, head: head}
}

func (f *fixture) writeFile(t *testing.T, name, body string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(f.agm, name), []byte(body), 0o644))
}

func (f *fixture) requestExists(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(f.agm, RequestFile))
	return err == nil
}

func (f *fixture) approvalRows(t *testing.T) int {
	t.Helper()
	var n int
	err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT COUNT(*) FROM supervisor_approvals")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	must(t, err)
	return n
}

func lcError(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an *ports.LcError, got %T: %v", err, err)
	}
	return lc
}

func TestADeployNowRequestWaivesTheIdleWaitOnlyForItsOwnAutoApproval(t *testing.T) {
	f := newFixture(t)
	const sha = "906a98eb6436e7f7070421295cc6da35a8b609e9"
	auto := DaemonSwapActor
	approval := func(commit string, by string) store.Approval {
		return store.Approval{ID: "a1", SupervisorID: "s", Requester: "daemon-update-kick", Purpose: "restart",
			Scope: "daemon", TargetCommit: &commit, Status: "approved", DecidedBy: &by}
	}
	ctx := context.Background()
	if f.svc.RequestedFor(ctx, approval(sha, auto)) {
		t.Fatal("no request file means a routine deploy, which still waits for idle")
	}
	f.writeFile(t, RequestFile, fmt.Sprintf(`{"sha":%q,"requested_by":"ui"}`, sha))
	if !f.svc.RequestedFor(ctx, approval(sha, auto)) {
		t.Fatal("a request for the same commit should waive the idle wait")
	}
	if f.svc.RequestedFor(ctx, approval("057668f9cb7d848b730c30f9e84a70ce54689396", auto)) {
		t.Fatal("an approval for another commit must not be waived")
	}
	if f.svc.RequestedFor(ctx, approval(sha, "AGM")) {
		t.Fatal("an approval not decided by daemon-swap must not be waived")
	}
}

func TestBehindCountsEveryCommitAndFlagsCodeChanges(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.svc.Ctx().Repo
	v, err := f.svc.Behind(ctx, repo, f.svc.LiveSHA)
	must(t, err)
	if v.Total != 3 || v.CodeCommits != 1 || !v.CodeChanged || v.TargetSHA != f.head {
		t.Fatalf("behind = %+v, want total 3, code commits 1, code changed, target head", v)
	}
	var subjects []string
	for _, c := range v.Commits {
		subjects = append(subjects, c.Subject)
	}
	if want := []string{"docs two", "fix the daemon", "docs one"}; !slices.Equal(subjects, want) {
		t.Fatalf("commit subjects = %q, want %q", subjects, want)
	}
	if got := v.JSON()["behind"]; got != uint64(3) {
		t.Fatalf("JSON behind = %v, want 3", got)
	}

	v, err = f.svc.Behind(ctx, repo, f.code[:8])
	must(t, err)
	if v.Total != 1 || v.CodeChanged {
		t.Fatalf("behind from the code commit = %+v, want total 1 and no code change", v)
	}

	before := len(f.git.calls)
	if _, err := f.svc.Behind(ctx, repo, "unknown"); err == nil {
		t.Fatal("a build without git cannot say how far behind it is, but Behind returned no error")
	}
	if len(f.git.calls) != before {
		t.Fatalf("Behind(\"unknown\") ran git %q; it must refuse before touching git", f.git.calls[before:])
	}
}

func TestStartWritesTheRequestAndKicksOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	approvalsBefore := f.approvalRows(t)
	out, err := f.svc.Start(ctx, &f.code)
	must(t, err)
	if out["started"] != true || out["sha"] != f.code {
		t.Fatalf("start result = %v, want started with the confirmed commit %s", out, f.code)
	}
	if f.kick.calls != 1 {
		t.Fatalf("kick calls = %d, want 1", f.kick.calls)
	}
	if n := f.approvalRows(t); n != approvalsBefore {
		t.Fatalf("supervisor_approvals rows went from %d to %d; the deploy-now path must not open an approval", approvalsBefore, n)
	}
	raw, err := os.ReadFile(filepath.Join(f.agm, RequestFile))
	must(t, err)
	var req map[string]any
	must(t, json.Unmarshal(raw, &req))
	if req["sha"] != f.code {
		t.Fatalf("request sha = %v, want the confirmed commit %s", req["sha"], f.code)
	}

	_, err = f.svc.Start(ctx, nil)
	lc := lcError(t, err)
	running, _ := lc.Body["running"].(map[string]any)
	if lc.Kind != ports.LcConflict || lc.Body["reason"] != "deploy_in_progress" || running["kind"] != "requested" {
		t.Fatalf("second start = %v, want deploy_in_progress with a requested run", err)
	}
	if f.kick.calls != 1 {
		t.Fatalf("kick calls after the refused second start = %d, want still 1", f.kick.calls)
	}
}

func TestStatusReportsTheLastSwapAttemptAndIgnoresABrokenRecord(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	st, err := f.svc.Status(ctx)
	must(t, err)
	if st["last_attempt"] != nil {
		t.Fatalf("last_attempt = %v with no record, want nil", st["last_attempt"])
	}
	if !slices.Equal(f.spawn.names, []string{fetchTaskName}) {
		t.Fatalf("status spawned %q, want exactly one %q", f.spawn.names, fetchTaskName)
	}

	f.writeFile(t, LastAttemptFile, "{not json")
	st, err = f.svc.Status(ctx)
	must(t, err)
	if st["last_attempt"] != nil {
		t.Fatalf("last_attempt = %v for a broken record, want nil", st["last_attempt"])
	}
	f.writeFile(t, LastAttemptFile, `{"sha":"","outcome":"rolled_back"}`)
	if f.svc.LastAttempt(ctx, f.agm) != nil {
		t.Fatal("a record without a sha must not count as a swap attempt")
	}

	f.writeFile(t, LastAttemptFile, fmt.Sprintf(`{"sha":%q,"started_at":"2026-11-30T02:00:00.000Z","finished_at":"2026-11-30T02:03:00.000Z","outcome":"rolled_back","stage":"supervisor","reason":"supervisor status 不健康或未知（stopped）","extra":1}`, f.code))
	st, err = f.svc.Status(ctx)
	must(t, err)
	la, _ := st["last_attempt"].(map[string]any)
	if la["sha"] != f.code || la["outcome"] != "rolled_back" || la["stage"] != "supervisor" {
		t.Fatalf("last_attempt = %v, want the sha, outcome and stage from the record", la)
	}
	if la["reason"] != "supervisor status 不健康或未知（stopped）" || la["detail"] != nil {
		t.Fatalf("last_attempt reason/detail = %v / %v, want the reason and a nil detail", la["reason"], la["detail"])
	}
	if _, has := la["extra"]; has {
		t.Fatal("last_attempt copied a field the record does not define")
	}
}

func (f *fixture) decision(t *testing.T, body string) {
	t.Helper()
	f.writeFile(t, DecisionFile, body)
}

func TestAutoDecisionReadsTheKickRecordAndDropsUnknownFields(t *testing.T) {
	f := newFixture(t)
	f.decision(t, `{"checked_at":"2026-12-05T04:58:00Z","next_check_at":"2026-12-05T05:03:00Z","outcome":"waiting_ci","message":"最新的候選 ef7a0a16 的 ubuntu-ci 還在跑","head_sha":"aaaa","live_sha":"bbbb","candidates":[{"sha":"ef7a0a16","state":"pending"},{"sha":"","state":"none"},{"sha":"c0ffee","state":"success"}],"extra":1}`)
	v := f.svc.AutoDecision(context.Background(), f.agm, testNow)
	if v == nil {
		t.Fatal("a decision record with an outcome and a checked_at must be reported")
	}
	if v["outcome"] != "waiting_ci" || v["checked_at"] != "2026-12-05T04:58:00Z" || v["next_check_at"] != "2026-12-05T05:03:00Z" {
		t.Fatalf("decision = %v, want the outcome and both timestamps", v)
	}
	if v["message"] != "最新的候選 ef7a0a16 的 ubuntu-ci 還在跑" || v["head_sha"] != "aaaa" {
		t.Fatalf("decision message/head = %v / %v", v["message"], v["head_sha"])
	}
	if v["target_sha"] != nil || v["stage"] != nil {
		t.Fatalf("target_sha/stage = %v / %v, want nil when the record has none", v["target_sha"], v["stage"])
	}
	want := []map[string]any{{"sha": "ef7a0a16", "state": "pending"}, {"sha": "c0ffee", "state": "success"}}
	if !jsonEqual(t, v["candidates"], want) {
		t.Fatalf("candidates = %v, want %v (no-sha candidates dropped)", v["candidates"], want)
	}
	if _, has := v["extra"]; has {
		t.Fatal("decision copied a field the record does not define")
	}
	if _, has := v["stale"]; has {
		t.Fatal("a fresh decision record must not be marked stale")
	}
}

func jsonEqual(t *testing.T, got, want any) bool {
	t.Helper()
	a, err := json.Marshal(got)
	must(t, err)
	b, err := json.Marshal(want)
	must(t, err)
	return string(a) == string(b)
}

func TestAutoDecisionIsNullForMissingBrokenOrUntimedRecords(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if f.svc.AutoDecision(ctx, f.agm, testNow) != nil {
		t.Fatal("no decision file means no decision")
	}
	cases := map[string]string{
		"a broken file":                    "{not json",
		"a record without an outcome":      `{"checked_at":"2026-12-05T04:58:00Z","message":"沒有 outcome"}`,
		"a record without checked_at":      `{"outcome":"waiting_ci","message":"沒有時間"}`,
		"a checked_at that does not parse": `{"checked_at":"不是時間","outcome":"waiting_ci"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f.decision(t, body)
			if v := f.svc.AutoDecision(ctx, f.agm, testNow); v != nil {
				t.Fatalf("decision = %v for %s, want nil", v, name)
			}
		})
	}
}

func TestAutoDecisionMarksARecordOlderThanFifteenMinutesStale(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.decision(t, `{"checked_at":"2026-12-05T04:44:59Z","outcome":"deploying"}`)
	v := f.svc.AutoDecision(ctx, f.agm, testNow)
	if v == nil || v["stale"] != true {
		t.Fatalf("decision = %v, want stale after 15 minutes and 1 second", v)
	}
	f.decision(t, `{"checked_at":"2026-12-05T04:45:01Z","outcome":"deploying"}`)
	v = f.svc.AutoDecision(ctx, f.agm, testNow)
	if _, has := v["stale"]; has {
		t.Fatalf("decision = %v, want no stale flag inside 15 minutes", v)
	}
}

func TestAutoDecisionKeepsAtMostTwentyCandidates(t *testing.T) {
	f := newFixture(t)
	var cands []map[string]any
	for i := range 25 {
		cands = append(cands, map[string]any{"sha": fmt.Sprintf("%08x", i), "state": "none"})
	}
	body, err := json.Marshal(map[string]any{"checked_at": "2026-12-05T04:59:00Z", "outcome": "lookback_exhausted", "candidates": cands})
	must(t, err)
	f.decision(t, string(body))
	v := f.svc.AutoDecision(context.Background(), f.agm, testNow)
	got, _ := v["candidates"].([]map[string]any)
	if len(got) != 20 {
		t.Fatalf("candidates = %d, want 20", len(got))
	}
}

func TestStatusCarriesTheAutoDecisionAndNullWithoutOne(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	st, err := f.svc.Status(ctx)
	must(t, err)
	if st["auto_decision"] != nil {
		t.Fatalf("auto_decision = %v with no record, want nil", st["auto_decision"])
	}
	f.decision(t, `{"checked_at":"2026-12-05T04:59:00Z","outcome":"ci_failed","message":"x"}`)
	st, err = f.svc.Status(ctx)
	must(t, err)
	d, _ := st["auto_decision"].(map[string]any)
	if d["outcome"] != "ci_failed" {
		t.Fatalf("auto_decision = %v, want the ci_failed record", st["auto_decision"])
	}
}

func TestARequestWithABlankShaIsNotReportedAsDeploymentInProgress(t *testing.T) {
	f := newFixture(t)
	f.writeFile(t, RequestFile, `{"sha":"   "}`)
	running, err := f.svc.InProgress(context.Background(), f.agm)
	must(t, err)
	if running != nil {
		t.Fatalf("in progress = %v for a blank sha, want nil", running)
	}
}

func TestStartRefusesWhileSomeoneHoldsARebuildOrRestartWindow(t *testing.T) {
	for _, resource := range maint.Resources {
		t.Run(resource, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			held, err := store.AcquireLease(ctx, f.store, store.AcquireLeaseRequest{Resource: resource, Owner: "fixer-bot", ExpiresAt: db.IsoIn(600), Detail: map[string]any{}})
			must(t, err)
			if held == nil {
				t.Fatal("the lease was not acquired")
			}
			_, err = f.svc.Start(ctx, nil)
			lc := lcError(t, err)
			running, _ := lc.Body["running"].(map[string]any)
			if lc.Kind != ports.LcConflict || running["kind"] != "lease" || running["resource"] != resource {
				t.Fatalf("start = %v, want a conflict on the held %s lease", err, resource)
			}
			if f.kick.calls != 0 || f.requestExists(t) {
				t.Fatalf("a refused start kicked %d times or wrote a request file", f.kick.calls)
			}
		})
	}
}

func TestStartRefusesDocsOnlyAndCommitsOffMain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, err := f.svc.Start(ctx, &f.docsOnly)
	if lc := lcError(t, err); lc.Body["reason"] != "nothing_to_deploy" {
		t.Fatalf("docs-only start = %v, want nothing_to_deploy", err)
	}
	if f.kick.calls != 0 || f.requestExists(t) {
		t.Fatalf("docs-only refusal kicked %d times or wrote a request file", f.kick.calls)
	}
	side := f.git.commit(f.live, "unreviewed", "godaemon/src/b.go")
	_, err = f.svc.Start(ctx, &side)
	if lc := lcError(t, err); lc.Body["reason"] != "target_not_on_main" {
		t.Fatalf("off-main start = %v, want target_not_on_main", err)
	}
	if f.kick.calls != 0 || f.requestExists(t) {
		t.Fatalf("off-main refusal kicked %d times or wrote a request file", f.kick.calls)
	}
}

func TestStartRefusesATargetOlderThanTheLiveBinary(t *testing.T) {
	f := newFixture(t)
	newer := f.git.commit(f.head, "newer live", "godaemon/src/b.go")
	f.git.refs["origin/main"] = newer
	f.svc.LiveSHA = newer[:8]
	_, err := f.svc.Start(context.Background(), &f.code)
	lc := lcError(t, err)
	if lc.Body["reason"] != "target_older_than_live" {
		t.Fatalf("start = %v, want target_older_than_live", err)
	}
	if !strings.Contains(lc.Body["message"].(string), "降版") {
		t.Fatalf("message = %v, want the downgrade warning", lc.Body["message"])
	}
	if f.kick.calls != 0 || f.requestExists(t) {
		t.Fatalf("downgrade refusal kicked %d times or wrote a request file", f.kick.calls)
	}
}

func TestAKickThatCannotStartRollsTheRequestBack(t *testing.T) {
	f := newFixture(t)
	f.kick.err = errors.New("Could not find service")
	ctx := context.Background()
	_, err := f.svc.Start(ctx, nil)
	lc := lcError(t, err)
	if lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "kick_start_failed" {
		t.Fatalf("start = %v, want unavailable kick_start_failed", err)
	}
	if f.requestExists(t) {
		t.Fatal("the request file was left behind; every later call would be refused with 409")
	}
	running, err := f.svc.InProgress(ctx, f.agm)
	must(t, err)
	if running != nil {
		t.Fatalf("in progress = %v after the rollback, want nil", running)
	}
}

func TestAnOldKickIsNamedBeforeAnythingIsWritten(t *testing.T) {
	f := newFixture(t)
	must(t, os.WriteFile(filepath.Join(f.agm, KickScript), []byte("#!/bin/bash\n# old\n"), 0o755))
	_, err := f.svc.Start(context.Background(), nil)
	lc := lcError(t, err)
	if lc.Kind != ports.LcUnavailable || lc.Body["reason"] != "kick_outdated" {
		t.Fatalf("start = %v, want unavailable kick_outdated", err)
	}
	if f.requestExists(t) || f.kick.calls != 0 {
		t.Fatalf("an outdated kick wrote a request (%v) or kicked %d times", f.requestExists(t), f.kick.calls)
	}
}

func TestRefuseBotCallerRejectsEveryBotHeaderEvenWhenItsValueIsEmptyOrNotUTF8(t *testing.T) {
	if err := RefuseBotCaller(http.Header{}); err != nil {
		t.Fatalf("a UI caller without bot headers was refused: %v", err)
	}
	headers := func(pairs ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(pairs); i += 2 {
			h.Add(pairs[i], pairs[i+1])
		}
		return h
	}
	cases := map[string]http.Header{
		"a bot id":              headers("X-AM-Bot-Id", "b1"),
		"a bot token":           headers("X-AM-Bot-Token", "not-the-token"),
		"both bot headers":      headers("X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "not-the-token"),
		"an empty bot token":    headers("X-AM-Bot-Token", ""),
		"a non UTF-8 bot token": headers("X-AM-Bot-Token", "\xff"),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			lc := lcError(t, RefuseBotCaller(h))
			if lc.Kind != ports.LcForbidden || lc.Body["reason"] != "ui_only" {
				t.Fatalf("headers %v = %+v, want forbidden ui_only", h, lc)
			}
		})
	}
}
