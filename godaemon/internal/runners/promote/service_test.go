//go:build unix

package promote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	testSID      = "sess-promote-1"
	testChildCwd = "/tmp/promote-child-worktree"
)

type fakeDeps struct {
	steps, saved []string
	save         SaveStep
	t            *testing.T
	child        *ChildBot
	project      *Project
	hasKids      bool
	taken        map[string]bool
	run          *ActiveRun
	locErr       error
	cfgDir       string
	nextID       int

	intentErr      error
	checkpointErr  error
	stopLockedErr  error
	stayRunning    bool
	createErr      error
	seedErr        error
	startErr       error
	stopErr        error
	newStillActive bool
	deleteErr      error
	retireFails    int

	hits map[string]func()

	childStopped  bool
	added         *config.BotCfg
	deleted       []string
	stoppedNew    []string
	abandoned     []string
	completed     bool
	retries       []string
	retireCalls   int
	retention     int
	seeded        []string
	started       []string
	notes         []string
	purged        []string
	identityHeld  bool
	identityTaken bool
}

type fakeGuard struct{ bot string }

func (g fakeGuard) BotID() ports.BotID { return g.bot }
func (fakeGuard) Held() bool           { return true }
func (fakeGuard) Unlock()              {}

func (f *fakeDeps) LockBot(_ context.Context, id string) (ports.BotLockGuard, error) {
	return fakeGuard{id}, nil
}
func (f *fakeDeps) Bot(_ context.Context, id string) (*ChildBot, error) {
	if f.child == nil || f.child.ID != id {
		return nil, nil
	}
	c := *f.child
	return &c, nil
}
func (f *fakeDeps) RefuseDefaultSession(*ChildBot) error { return nil }
func (f *fakeDeps) Project(context.Context, string) (*Project, error) {
	return f.project, nil
}
func (f *fakeDeps) HasDescendants(context.Context, string) (bool, error) { return f.hasKids, nil }
func (f *fakeDeps) TakenNames(context.Context, string) (func(string) bool, error) {
	return func(n string) bool { return f.taken[n] }, nil
}
func (f *fakeDeps) RemapDeprecatedModel(_, m string) (string, bool) {
	if m == "opus" {
		return "claude-opus-5-5", true
	}
	return "", false
}
func (f *fakeDeps) CanonicalModel(_, m string) string {
	if m == "opus" {
		return "claude-opus-5-5"
	}
	return m
}
func (f *fakeDeps) NormalizeEffort(_ string, e *string) (*string, error) {
	if e != nil && *e == "bogus" {
		return nil, errors.New("effort: bogus")
	}
	return e, nil
}
func (f *fakeDeps) ActiveRun(_ context.Context, id string) (*ActiveRun, error) {
	if id != f.child.ID {
		if f.newStillActive || len(f.stoppedNew) == 0 && (len(f.started) > 0 || f.stopErr != nil) {
			return &ActiveRun{ID: "new-run"}, nil
		}
		return nil, nil
	}
	if f.childStopped && !f.stayRunning {
		return nil, nil
	}
	return f.run, nil
}
func (f *fakeDeps) LocateLive(context.Context, *ActiveRun) (Located, error) {
	if f.locErr != nil {
		return Located{}, f.locErr
	}
	l, ok := LocateFromConfigDir(f.cfgDir, 4242)
	if !ok {
		return PickLive(nil)
	}
	return PickLive([]Located{l})
}
func (f *fakeDeps) LocateRecorded(context.Context, string) (Located, error) {
	return PickRecorded("", nil)
}
func (f *fakeDeps) IdentityConfigDir(context.Context, *string) (string, error) { return f.cfgDir, nil }
func (f *fakeDeps) NewID() string {
	f.nextID++
	return fmt.Sprintf("id%04d", f.nextID)
}
func (f *fakeDeps) BeginIntent(context.Context, string, string, map[string]any) (Intent, error) {
	if f.intentErr != nil {
		return Intent{}, f.intentErr
	}
	return Intent{ID: "intent-1"}, nil
}
func (f *fakeDeps) SavePromote(_ context.Context, _ Intent, step string, p map[string]any) error {
	f.steps = append(f.steps, step)
	if f.save != nil {
		return f.save(step, p)
	}
	return nil
}
func (f *fakeDeps) NotifyPreserved(_ context.Context, _ Intent, paths []string) error {
	f.saved = append(f.saved, paths...)
	return nil
}
func (f *fakeDeps) AbandonIntent(_ context.Context, _ Intent, why string) error {
	f.abandoned = append(f.abandoned, why)
	return nil
}
func (f *fakeDeps) CompleteIntent(context.Context, Intent) { f.completed = true }
func (f *fakeDeps) SpawnRetry(_ Intent, why string)        { f.retries = append(f.retries, why) }
func (f *fakeDeps) Checkpoint(context.Context, string, Located) error {
	return f.checkpointErr
}
func (f *fakeDeps) StopChildForPromoteLocked(ctx context.Context, g ports.BotLockGuard, _ string, _ Intent) error {
	return f.StopBotLocked(ctx, g)
}
func (f *fakeDeps) StopBotLocked(_ context.Context, g ports.BotLockGuard) error {
	if g.BotID() != f.child.ID {
		f.stoppedNew = append(f.stoppedNew, g.BotID())
		return f.stopErr
	}
	if f.stopLockedErr != nil {
		return f.stopLockedErr
	}
	f.childStopped = true
	return nil
}
func (f *fakeDeps) AdmitIdentity(context.Context, *string) func() {
	f.identityHeld = true
	return func() { f.identityHeld = false }
}
func (f *fakeDeps) IdentityStillExists(context.Context, *string) error {
	f.identityTaken = f.identityHeld
	return nil
}
func (f *fakeDeps) AddBotToConfig(_ context.Context, _ string, b config.BotCfg) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.added = &b
	return nil
}
func (f *fakeDeps) SeedSessionRun(_ context.Context, childID, newID, sid, transcript string) error {
	if f.seedErr != nil {
		return f.seedErr
	}
	f.seeded = []string{childID, newID, sid, transcript}
	return nil
}
func (f *fakeDeps) StartResume(_ context.Context, id string) (string, error) {
	if f.startErr != nil {
		return "", f.startErr
	}
	f.started = append(f.started, id)
	return "run-new", nil
}
func (f *fakeDeps) TryLockBot(id string) (ports.BotLockGuard, bool) { return fakeGuard{id}, true }
func (f *fakeDeps) DeleteBotFromConfig(_ context.Context, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	f.added = nil
	return nil
}
func (f *fakeDeps) InsertSystemNote(_ context.Context, _ string, text string) {
	f.notes = append(f.notes, text)
}
func (f *fakeDeps) RetireChild(context.Context, string, Intent) (bool, error) {
	f.retireCalls++
	if f.retireCalls <= f.retireFails {
		return false, errors.New("disk I/O error")
	}
	return true, nil
}
func (f *fakeDeps) ScheduleRetention()                           { f.retention++ }
func (f *fakeDeps) PurgeBotDir(_ context.Context, id string)     { f.purged = append(f.purged, id) }
func (f *fakeDeps) Emit(context.Context, string, map[string]any) {}
func (f *fakeDeps) Hit(_ context.Context, point, _ string) {
	if h := f.hits[point]; h != nil {
		h()
	}
}

type rig struct {
	f    *fakeDeps
	s    *Service
	root string
	repo string
}

func (r *rig) src() string {
	return filepath.Join(r.f.cfgDir, "projects", CwdKey(testChildCwd), testSID+".jsonl")
}

func (r *rig) dest() string {
	return filepath.Join(r.f.cfgDir, "projects", CwdKey(r.repo), testSID+".jsonl")
}

func newRig(t *testing.T, withSession bool) *rig {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	identity := "cc-a"
	f := &fakeDeps{
		t:       t,
		child:   &ChildBot{ID: "kid-id", ProjectID: "proj", Name: "kid", Kind: "claude", ManagedBy: "child", Model: strPtr("opus"), Identity: &identity, Env: map[string]string{"A": "1"}},
		project: &Project{ID: "proj", Host: "local", Path: repo},
		taken:   map[string]bool{"kid": true},
		run:     &ActiveRun{ID: "run-kid", PaneID: "pane-kid"},
		cfgDir:  filepath.Join(root, "cc-a"),
		hits:    map[string]func(){},
	}
	r := &rig{f: f, root: root, repo: repo}
	r.s = &Service{D: f, Allow: func(string) error { return nil }, Sleep: func(time.Duration) {}}
	if withSession {
		mustWrite(t, r.src(), "{\"type\":\"user\",\"message\":\"先做 X\"}\n")
		mustWrite(t, filepath.Join(f.cfgDir, "sessions", "4242.json"), fmt.Sprintf(`{"pid":4242,"sessionId":%q,"cwd":%q}`, testSID, testChildCwd))
	}
	return r
}

func strPtr(s string) *string { return &s }

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func appendTo(t *testing.T, p, s string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("not an LcError: %v", err)
	}
	if lc.Kind != ports.LcConflict {
		return string(lc.Kind)
	}
	s, _ := lc.Body["reason"].(string)
	return s
}

func (r *rig) promote(req Request) (map[string]any, error) {
	return r.s.Promote(context.Background(), "kid-id", req)
}

func TestTheCwdDirectoryNameIsEveryNonAlphanumericTurnedIntoADash(t *testing.T) {
	if got := CwdKey("/Users/me/.config/agents-manager"); got != "-Users-me--config-agents-manager" {
		t.Fatal(got)
	}
}

func TestAChildBecomesATopLevelBotOnTheSameSession(t *testing.T) {
	r := newRig(t, true)
	out, err := r.promote(Request{Name: strPtr("kid-top"), Model: strPtr("opus")})
	if err != nil {
		t.Fatal(err)
	}
	if out["name"] != "kid-top" {
		t.Fatalf("name %v", out["name"])
	}
	remapped, _ := out["remapped"].(map[string]any)
	if m, _ := remapped["model"].(map[string]any); m["to"] != "claude-opus-5-5" || m["from"] != "opus" {
		t.Fatalf("remapped %v", out["remapped"])
	}
	from, _ := out["promoted_from"].(map[string]any)
	if from["session_id"] != testSID || from["bot_id"] != "kid-id" {
		t.Fatalf("promoted_from %v", from)
	}
	if rid, _ := out["run_id"].(*string); rid == nil || *rid != "run-new" {
		t.Fatalf("run_id %v", out["run_id"])
	}
	if out["transcript_path"] != r.dest() {
		t.Fatalf("transcript_path %v", out["transcript_path"])
	}
	if !exists(r.src()) || mustRead(t, r.dest()) != mustRead(t, r.src()) {
		t.Fatal("transcript must be copied to the project cwd, not moved")
	}
	newID, _ := out["bot_id"].(string)
	b := r.f.added
	if b == nil || b.ID == nil || *b.ID != newID {
		t.Fatalf("new bot not added to config: %+v", b)
	}
	if b.Kind != "claude" || b.Model == nil || *b.Model != "claude-opus-5-5" || b.Identity == nil || *b.Identity != "cc-a" || !b.InjectHooks || b.Autostart || !b.ManagerUse || len(b.Args) != 0 || b.Env["A"] != "1" {
		t.Fatalf("bot cfg %+v", b)
	}
	if fmt.Sprint(r.f.seeded) != fmt.Sprint([]string{"kid-id", newID, testSID, r.dest()}) {
		t.Fatalf("seed %v", r.f.seeded)
	}
	if fmt.Sprint(r.f.started) != fmt.Sprint([]string{newID}) {
		t.Fatalf("start %v", r.f.started)
	}
	if !r.f.childStopped || r.f.retireCalls != 1 || r.f.retention != 1 || !r.f.completed || len(r.f.abandoned) != 0 {
		t.Fatalf("child not retired cleanly: %+v", r.f)
	}
	if fmt.Sprint(r.f.purged) != "[kid-id]" || len(r.f.notes) != 1 {
		t.Fatalf("purged %v notes %v", r.f.purged, r.f.notes)
	}
	if !r.f.identityTaken || r.f.identityHeld {
		t.Fatal("identity must be re-checked under the admit fence and released afterwards")
	}
}

func TestATranscriptAppendAfterStagingIsIncludedInThePromotedSession(t *testing.T) {
	r := newRig(t, true)
	r.f.hits["promote_after_intent"] = func() {
		appendTo(t, r.src(), "{\"type\":\"assistant\",\"message\":\"last-before-stop\"}\n")
	}
	if _, err := r.promote(Request{}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, r.dest()); got != mustRead(t, r.src()) || !strings.Contains(got, "last-before-stop") {
		t.Fatalf("seeded copy misses the final message: %q", got)
	}
}

func TestStagingATranscriptOntoItselfIsANoop(t *testing.T) {
	r := newRig(t, true)
	before := mustRead(t, r.src())
	st := testStage(r.src(), r.src())
	err := st.stage(testSID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Dest != r.src() || len(st.Created) != 0 || mustRead(t, r.src()) != before {
		t.Fatalf("%+v", st)
	}
}

func TestADestinationReplacedAfterStagingIsNeverOverwritten(t *testing.T) {
	r := newRig(t, true)
	r.f.hits["promote_after_intent"] = func() {
		if err := os.Remove(r.dest()); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, r.dest(), "owned by someone else\n")
	}
	_, err := r.promote(Request{})
	if reason(t, err) != "transcript_copy_failed" {
		t.Fatal(err)
	}
	if mustRead(t, r.dest()) != "owned by someone else\n" {
		t.Fatal("replaced destination was overwritten")
	}
	if !r.f.childStopped || r.f.added != nil || len(r.f.retries) != 1 {
		t.Fatalf("stopped=%v added=%v retries=%v", r.f.childStopped, r.f.added, r.f.retries)
	}
}

func TestAnIncompleteFinalJSONLRecordCannotBePromoted(t *testing.T) {
	r := newRig(t, true)
	r.f.hits["promote_after_intent"] = func() { appendTo(t, r.src(), `{"type":"assistant"`) }
	_, err := r.promote(Request{})
	if reason(t, err) != "transcript_copy_failed" {
		t.Fatal(err)
	}
	if !r.f.childStopped || r.f.added != nil || !exists(r.src()) {
		t.Fatal("an incomplete transcript must not become a bot")
	}
}

func TestWithoutANameTheChildNameIsReusedWithASuffixWhileTheChildStillHoldsIt(t *testing.T) {
	r := newRig(t, true)
	out, err := r.promote(Request{})
	if err != nil {
		t.Fatal(err)
	}
	if out["name"] != "kid-1" {
		t.Fatal(out["name"])
	}
}

func TestAnExplicitNameInUseIsRefused(t *testing.T) {
	r := newRig(t, true)
	r.f.taken["taken"] = true
	if _, err := r.promote(Request{Name: strPtr("taken")}); reason(t, err) != "bot name already in use" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied before the name was settled")
	}
}

func TestAnInvalidNameIsABadRequest(t *testing.T) {
	r := newRig(t, true)
	_, err := r.promote(Request{Name: strPtr("a@b")})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcBad || lc.Message != "bot name: "+BotNameRE {
		t.Fatalf("%#v", err)
	}
}

func TestNoSessionMeansNothingMoves(t *testing.T) {
	r := newRig(t, false)
	if _, err := r.promote(Request{}); reason(t, err) != "session_not_found" {
		t.Fatal(err)
	}
	if r.f.childStopped || r.f.added != nil || exists(r.dest()) {
		t.Fatal("something moved")
	}
}

func TestAnUpstreamLocateFailureMovesNothing(t *testing.T) {
	r := newRig(t, true)
	r.f.locErr = &ports.LcError{Kind: ports.LcUpstream, Message: "herdr down"}
	if _, err := r.promote(Request{}); reason(t, err) != string(ports.LcUpstream) {
		t.Fatal(err)
	}
	if r.f.childStopped || r.f.added != nil || exists(r.dest()) {
		t.Fatal("something moved")
	}
}

func TestAStoppedChildUsesItsRecordedSessionOrIsRefused(t *testing.T) {
	r := newRig(t, true)
	r.f.run = nil
	if _, err := r.promote(Request{}); reason(t, err) != "session_not_found" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied without a recorded session")
	}
}

func TestAnExistingDifferentTranscriptIsNeverOverwritten(t *testing.T) {
	r := newRig(t, true)
	mustWrite(t, r.dest(), "別人的對話\n")
	if _, err := r.promote(Request{}); reason(t, err) != "transcript_exists" {
		t.Fatal(err)
	}
	if mustRead(t, r.dest()) != "別人的對話\n" || r.f.childStopped || r.f.added != nil {
		t.Fatal("existing transcript touched or promote went on")
	}
}

func TestThePromotedCopyAndItsNewDirectoriesArePrivate(t *testing.T) {
	r := newRig(t, true)
	if err := os.Chmod(r.src(), 0o644); err != nil {
		t.Fatal(err)
	}
	companion := filepath.Join(filepath.Dir(r.src()), testSID)
	mustWrite(t, filepath.Join(companion, "sub", "n.txt"), "x")
	if err := os.Chmod(filepath.Join(companion, "sub", "n.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(companion, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := r.promote(Request{Name: strPtr("kid-priv")}); err != nil {
		t.Fatal(err)
	}
	mode := func(p string) os.FileMode {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	cd := filepath.Join(filepath.Dir(r.dest()), testSID)
	for p, want := range map[string]os.FileMode{
		r.dest():                          0o600,
		filepath.Dir(r.dest()):            0o700,
		filepath.Join(cd, "sub", "n.txt"): 0o600,
		filepath.Join(cd, "sub"):          0o700,
	} {
		if got := mode(p); got != want {
			t.Fatalf("%s: %o want %o", p, got, want)
		}
	}
}

func TestASymlinkedSourceTranscriptIsRefused(t *testing.T) {
	r := newRig(t, true)
	secret := filepath.Join(r.root, "secret.txt")
	mustWrite(t, secret, "TOKEN\n")
	if err := os.Remove(r.src()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, r.src()); err != nil {
		t.Fatal(err)
	}
	r.f.locErr = nil
	err := testStage(r.src(), r.dest()).stage(testSID)
	if reason(t, err) != "transcript_copy_failed" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("followed the symlink")
	}
}

func TestAHalfCopiedCompanionDirectoryIsNotLeftBehind(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads mode-000 files")
	}
	r := newRig(t, true)
	companion := filepath.Join(filepath.Dir(r.src()), testSID)
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		mustWrite(t, filepath.Join(companion, n), "x")
	}
	if err := os.Chmod(filepath.Join(companion, "b.txt"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(companion, "b.txt"), 0o644) })
	_, _ = r.promote(Request{Name: strPtr("kid-half")})
	if exists(filepath.Join(filepath.Dir(r.dest()), testSID)) {
		t.Fatal("half a companion directory was left behind")
	}
}

func TestOnlyChildrenAreAccepted(t *testing.T) {
	r := newRig(t, true)
	r.f.child.ManagedBy = "user"
	if _, err := r.promote(Request{}); reason(t, err) != "not_child" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied")
	}
}

func TestOnlyClaudeLocalChildrenAreAccepted(t *testing.T) {
	r := newRig(t, true)
	r.f.child.Kind = "codex"
	if _, err := r.promote(Request{}); reason(t, err) != "unsupported_kind" {
		t.Fatal(err)
	}
	r.f.child.Kind = "claude"
	r.f.project.Host = "m4p"
	if _, err := r.promote(Request{}); reason(t, err) != "remote_not_supported" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied")
	}
}

func TestADeletedOrMissingChildIsNotFound(t *testing.T) {
	r := newRig(t, true)
	r.f.child.Deleted = true
	if _, err := r.promote(Request{}); reason(t, err) != string(ports.LcNotFound) {
		t.Fatal(err)
	}
	r.f.child = nil
	if _, err := r.promote(Request{}); reason(t, err) != string(ports.LcNotFound) {
		t.Fatal(err)
	}
}

func TestAChildWithItsOwnChildrenIsRefused(t *testing.T) {
	r := newRig(t, true)
	r.f.hasKids = true
	if _, err := r.promote(Request{}); reason(t, err) != "has_children" {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied")
	}
}

func TestARollbackThatCouldNotStopTheNewBotIsNotReportedAsRolledBack(t *testing.T) {
	r := newRig(t, true)
	r.f.stopErr = errors.New("disk I/O error")
	st := testStage(r.src(), r.dest())
	if err := st.stage(testSID); err != nil {
		t.Fatal(err)
	}
	if r.s.giveUpNewBot(context.Background(), Intent{}, "new", st, "test") {
		t.Fatal("a new bot that could not be stopped was reported as rolled back")
	}
	if len(r.f.deleted) > 0 || !exists(r.dest()) {
		t.Fatal("removed while stop failed")
	}
	r.f.stopErr = nil
	r.f.deleteErr = errors.New("config locked")
	if r.s.giveUpNewBot(context.Background(), Intent{}, "new", st, "test") {
		t.Fatal("a new bot left in config was reported as rolled back")
	}
	if !exists(r.dest()) {
		t.Fatal("the copy a bot still in config resumes from was removed")
	}
}

func TestRollbackRechecksActiveAfterStop(t *testing.T) {
	r := newRig(t, true)
	r.f.newStillActive = true
	st := testStage(r.src(), r.dest())
	if err := st.stage(testSID); err != nil {
		t.Fatal(err)
	}
	if r.s.giveUpNewBot(context.Background(), Intent{}, "new", st, "test") || len(r.f.stoppedNew) != 1 || len(r.f.deleted) != 0 || !exists(r.dest()) || len(r.f.retries) != 1 {
		t.Fatal("active bot must keep config and transcript pending retry")
	}
}

func TestAFailedStartRollsBackTheNewBotAndTheCopy(t *testing.T) {
	r := newRig(t, true)
	r.f.startErr = errors.New("agent.start refused")
	_, err := r.promote(Request{Name: strPtr("kid-top")})
	if reason(t, err) != "promote_start_failed" {
		t.Fatal(err)
	}
	var lc *ports.LcError
	errors.As(err, &lc)
	if lc.Body["rolled_back"] != true || lc.Body["child_stopped"] != true {
		t.Fatalf("%v", lc.Body)
	}
	if r.f.added != nil || len(r.f.deleted) != 1 || exists(r.dest()) || !exists(r.src()) {
		t.Fatal("new bot or copy not rolled back")
	}
	if len(r.f.saved) != 1 || mustRead(t, r.f.saved[0]) != mustRead(t, r.src()) || r.f.retireCalls != 0 || fmt.Sprint(r.f.abandoned) != "[start failed; rolled back]" {
		t.Fatalf("retire=%d abandoned=%v", r.f.retireCalls, r.f.abandoned)
	}
}

func TestAFailedSeedRollsBackWithoutStarting(t *testing.T) {
	r := newRig(t, true)
	r.f.seedErr = errors.New("seed failed")
	if _, err := r.promote(Request{Name: strPtr("kid-top")}); reason(t, err) != "promote_start_failed" {
		t.Fatal(err)
	}
	if len(r.f.started) != 0 || r.f.added != nil || exists(r.dest()) {
		t.Fatal("started or left the new bot")
	}
}

func TestAFailedCheckpointLeavesTheChildRunning(t *testing.T) {
	r := newRig(t, true)
	r.f.checkpointErr = errors.New("disk I/O error")
	_, err := r.promote(Request{})
	if reason(t, err) != "promote_checkpoint_failed" {
		t.Fatal(err)
	}
	if r.f.childStopped || exists(r.dest()) || r.f.added != nil || fmt.Sprint(r.f.abandoned) != "[checkpoint failed; rolled back]" {
		t.Fatal("checkpoint failure must leave everything as it was")
	}
	r.f.checkpointErr = nil
	if _, err := r.promote(Request{Name: strPtr("kid-top")}); err != nil {
		t.Fatal(err)
	}
}

func TestAChildThatCannotBeStoppedRollsTheCopyBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fakeDeps)
	}{
		{"stop error", func(f *fakeDeps) { f.stopLockedErr = errors.New("busy") }},
		{"still running", func(f *fakeDeps) { f.stayRunning = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, true)
			tc.set(r.f)
			if _, err := r.promote(Request{}); reason(t, err) != "stop_failed" {
				t.Fatal(err)
			}
			if exists(r.dest()) || r.f.added != nil || fmt.Sprint(r.f.abandoned) != "[stop failed; rolled back]" {
				t.Fatal("not rolled back")
			}
		})
	}
}

func TestAFailedCreateRollsTheCopyBack(t *testing.T) {
	r := newRig(t, true)
	r.f.createErr = errors.New("not-in-config")
	_, err := r.promote(Request{})
	if reason(t, err) != "promote_create_failed" {
		t.Fatal(err)
	}
	if exists(r.dest()) || len(r.f.started) != 0 || r.f.identityHeld {
		t.Fatal("copy kept, bot started or identity fence leaked")
	}
}

func TestAFailedChildRetirementRollsTheNewBotBackInsteadOfLeavingTwo(t *testing.T) {
	r := newRig(t, true)
	r.f.retireFails = 3
	_, err := r.promote(Request{Name: strPtr("kid-top")})
	if reason(t, err) != "promote_child_not_removed" {
		t.Fatal(err)
	}
	if r.f.retireCalls != 3 {
		t.Fatalf("retire tried %d times", r.f.retireCalls)
	}
	if r.f.added != nil || exists(r.dest()) || len(r.f.stoppedNew) != 1 || r.f.completed {
		t.Fatal("two live bots left behind")
	}
}

func TestAChildRetirementThatSucceedsOnRetryFinishes(t *testing.T) {
	r := newRig(t, true)
	r.f.retireFails = 2
	if _, err := r.promote(Request{Name: strPtr("kid-top")}); err != nil {
		t.Fatal(err)
	}
	if r.f.retireCalls != 3 || !r.f.completed {
		t.Fatalf("retire=%d", r.f.retireCalls)
	}
}

func TestAPromoteThatCannotRecordItsIntentStopsNothing(t *testing.T) {
	r := newRig(t, true)
	r.f.intentErr = errors.New("disk I/O error")
	if _, err := r.promote(Request{}); err == nil {
		t.Fatal("went on without an intent")
	}
	if r.f.childStopped || exists(filepath.Dir(r.dest())) || len(r.f.steps) != 0 {
		t.Fatal("child stopped or copy kept")
	}
}

func TestABadEffortIsRefusedBeforeAnythingMoves(t *testing.T) {
	r := newRig(t, true)
	_, err := r.promote(Request{Effort: strPtr("bogus")})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcBad {
		t.Fatal(err)
	}
	if exists(r.dest()) {
		t.Fatal("copied")
	}
}
