//go:build unix

package agycopy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "sqlite3" {
		os.Exit(sqliteCLI(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func sqliteCLI(args []string) int {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		args = args[1:]
	}
	text := ""
	if len(args) > 1 {
		text = args[1]
	} else {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return 2
		}
		text = string(raw)
	}
	d, err := sql.Open("sqlite", "file:"+args[0])
	if err != nil {
		return 2
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	rows, err := d.Query(text)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	for rows.Next() {
		vals, ptrs := make([]sql.NullString, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return 1
		}
		line := make([]string, len(cols))
		for i, v := range vals {
			line[i] = v.String
		}
		fmt.Println(strings.Join(line, "|"))
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	return 0
}

const (
	srcID  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	oldDir = "/Users/u/project/old-root/projects/wt"
	newDir = "/Users/u/project/wt"
)

type fakeHosts struct {
	gen       uint64
	fenceErr  error
	unknown   bool
	connected bool
	homeErr   error
	home      string
}

func (h *fakeHosts) Fence(_ context.Context, host string) (*ports.HostFence, error) {
	if h.fenceErr != nil || h.unknown {
		return nil, h.fenceErr
	}
	return &ports.HostFence{HostID: host, Generation: h.gen}, nil
}

func (h *fakeHosts) Connected(context.Context, ports.HostFence) bool { return h.connected }

func (h *fakeHosts) Home(context.Context, ports.HostFence) (string, error) { return h.home, h.homeErr }

func (h *fakeHosts) RemotePath(context.Context, ports.HostFence) string { return "" }

type fakeIdentities struct {
	home string
	byID map[string]ports.IdentityInfo
}

func (i *fakeIdentities) ForHost(_ context.Context, host, name string) *ports.IdentityInfo {
	if v, ok := i.byID[host+"/"+name]; ok {
		return &v
	}
	return nil
}

func (i *fakeIdentities) LocalHome() string { return i.home }

type hookExec struct {
	ports.HostExecPort
	before func(cmd string)
	fail   func(cmd string) error
	cmds   []string
}

func (e *hookExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	e.cmds = append(e.cmds, cmd)
	if e.before != nil {
		e.before(cmd)
	}
	if e.fail != nil {
		if err := e.fail(cmd); err != nil {
			return ports.ExecResult{}, err
		}
	}
	return e.HostExecPort.Exec(ctx, fence, cmd, stdin)
}

type env struct {
	t         *testing.T
	s         *Service
	store     *db.CoreStore
	file      string
	home      string
	exec      *hookExec
	hosts     *fakeHosts
	ids       *fakeIdentities
	remoteGen uint64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	cli, err := exec.LookPath("sqlite3")
	if err != nil {
		if cli, err = os.Executable(); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	if err := os.Symlink(cli, filepath.Join(bin, "sqlite3")); err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(bin, "fake-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nwhile [ \"$1\" != u@box ]; do shift; done\nshift\nexec /bin/sh -c \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	e := &env{t: t, home: t.TempDir(), remoteGen: 4}
	e.hosts = &fakeHosts{connected: true}
	e.ids = &fakeIdentities{home: e.home, byID: map[string]ports.IdentityInfo{}}
	e.exec = &hookExec{HostExecPort: hostexec.New(hostexec.Config{Local: localfs.New(), SSHBinary: ssh, Resolve: func(id ports.HostID) (hostexec.HostEntry, bool) {
		return hostexec.HostEntry{Cfg: hosts.HostCfg{Name: string(id), SSH: "u@box"}, Generation: e.remoteGen}, true
	}})}
	e.store, e.file = testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, created_at) VALUES ('p','/p','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('ag','p','ag','agy','t1','2026-01-01T00:00:00.000Z'), ('ag2','p','ag2','agy','t2','2026-01-01T00:00:00.000Z');`)
	e.s, err = New(Deps{Store: e.store, Exec: e.exec, Hosts: e.hosts, Identities: e.ids})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func agyDir(home string) string { return filepath.Join(home, ".gemini", "antigravity-cli") }

func dbFile(home, id string) string {
	return filepath.Join(agyDir(home), "conversations", id+".db")
}

func brainFile(home, id string) string {
	return filepath.Join(agyDir(home), "brain", id, ".system_generated", "t.jsonl")
}

func query(t *testing.T, file, text string) string {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query(text)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

func conversation(t *testing.T, home, id, extra string) {
	t.Helper()
	for _, dir := range []string{filepath.Dir(dbFile(home, id)), filepath.Dir(brainFile(home, id))} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(brainFile(home, id), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	query(t, dbFile(home, id), "CREATE TABLE trajectory_meta (trajectory_id text, cascade_id text); INSERT INTO trajectory_meta VALUES ('t','"+id+"');"+extra)
}

func names(t *testing.T, home string) []string {
	t.Helper()
	var out []string
	for _, sub := range []string{"conversations", "brain"} {
		list, err := os.ReadDir(filepath.Join(agyDir(home), sub))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range list {
			out = append(out, sub+"/"+f.Name())
		}
	}
	return out
}

func (e *env) onlySourceLeft() {
	e.t.Helper()
	if got := names(e.t, e.home); !reflect.DeepEqual(got, []string{"conversations/" + srcID + ".db", "brain/" + srcID}) {
		e.t.Fatalf("a failed copy must leave nothing behind: %v", got)
	}
}

func lenField(n uint64, payload []byte) []byte {
	out := binary.AppendUvarint(nil, n<<3|2)
	return append(binary.AppendUvarint(out, uint64(len(payload))), payload...)
}

func intField(n, v uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, n<<3), v)
}

func meta(root string) []byte {
	uri := []byte("file://" + root)
	git := slices.Concat(lenField(1, []byte("owner/repo")), lenField(2, []byte("git@example.com:owner/repo.git")), lenField(4, []byte("main")))
	ws := slices.Concat(lenField(1, uri), lenField(2, uri), lenField(3, git))
	stamp := slices.Concat(intField(1, 1_764_000_000), intField(2, 76_000_000))
	return slices.Concat(lenField(1, ws), lenField(2, stamp), lenField(3, []byte("5507d8b7-7cdf-46ff-9ac0-36a84f639a02")),
		lenField(6, []byte("081c0922-6148-45e5-8df2-719f211c84a3")), lenField(7, uri), lenField(18, []byte("default-cli-project")))
}

func step(root string) []byte { return lenField(2, []byte("run in "+root+"/src")) }

func workspaceTables(root string) string {
	return fmt.Sprintf(`CREATE TABLE trajectory_metadata_blob (id text DEFAULT 'main', data blob, PRIMARY KEY (id));
CREATE TABLE steps (idx integer, step_payload blob, metadata blob, PRIMARY KEY (idx));
INSERT INTO trajectory_metadata_blob VALUES ('main', X'%X');
INSERT INTO steps VALUES (0, X'%X', X'0801'), (1, X'%X', NULL);`, meta(root), step(root), step("/elsewhere"))
}

func TestACloneGetsItsOwnIDAndLeavesTheSourceAlone(t *testing.T) {
	e := newEnv(t)
	e.home = filepath.Join(e.home, "o'brien")
	e.ids.home = e.home
	conversation(t, e.home, srcID, "")
	before, err := os.ReadFile(dbFile(e.home, srcID))
	if err != nil {
		t.Fatal(err)
	}
	next, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next == srcID || len(next) != 36 || next[14] != '4' || !strings.ContainsRune("89ab", rune(next[19])) {
		t.Fatalf("new id = %q", next)
	}
	if got := query(t, dbFile(e.home, next), "SELECT cascade_id FROM trajectory_meta"); got != next {
		t.Fatalf("the copy still calls itself %q", got)
	}
	if after, err := os.ReadFile(dbFile(e.home, srcID)); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the source changed: %v", err)
	}
	if raw, err := os.ReadFile(brainFile(e.home, next)); err != nil || string(raw) != "x" {
		t.Fatalf("brain: %q %v", raw, err)
	}
	again, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, nil)
	if err != nil || again == next {
		t.Fatalf("every copy has its own id: %q %v", again, err)
	}
}

func TestACopyThatCannotBeMadeFailsAndLeavesNothing(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	for _, id := range []string{"", "../x", "a b", "a'b", strings.Repeat("a", 65)} {
		if _, err := e.s.CloneConversation(context.Background(), "local", nil, id, nil); err == nil || !strings.HasPrefix(err.Error(), "bad conversation id") {
			t.Fatalf("%q: %v", id, err)
		}
	}
	if len(e.exec.cmds) != 0 {
		t.Fatalf("a bad id reached the shell: %v", e.exec.cmds)
	}
	if _, err := e.s.CloneConversation(context.Background(), "local", nil, "nope", nil); err == nil || !strings.Contains(err.Error(), "no conversation nope") || IsSQLite3Missing(err) {
		t.Fatalf("missing source: %v", err)
	}
	e.onlySourceLeft()
	query(t, dbFile(e.home, srcID), "DROP TABLE trajectory_meta")
	if _, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, nil); err == nil {
		t.Fatal("a copy that cannot be renamed is not a copy")
	}
	e.onlySourceLeft()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if id, err := e.s.CloneConversation(ctx, "local", nil, srcID, nil); err == nil || id != "" {
		t.Fatalf("canceled: %q %v", id, err)
	}
	e.onlySourceLeft()
}

func TestAHostWithoutSQLite3SaysSo(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	t.Setenv("PATH", t.TempDir())
	_, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, nil)
	if !IsSQLite3Missing(err) || err.Error() != "agy_sqlite3_missing: `local` 上沒有 sqlite3 指令，無法複製 agy 對話" {
		t.Fatalf("%v", err)
	}
	e.onlySourceLeft()
	if IsSQLite3Missing(nil) || IsSQLite3Missing(errors.New("other")) {
		t.Fatal("only the missing command has this code")
	}
}

func TestACopyIsMovedToTheBotsCurrentDirectory(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, workspaceTables(oldDir))
	for _, c := range []struct {
		cwd  string
		want string
	}{{"  " + newDir + "/ ", newDir}, {oldDir, oldDir}, {"  ", oldDir}} {
		next, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, &c.cwd)
		if err != nil {
			t.Fatalf("%q: %v", c.cwd, err)
		}
		if got, want := query(t, dbFile(e.home, next), "SELECT hex(data) FROM trajectory_metadata_blob"), fmt.Sprintf("%X", meta(c.want)); got != want {
			t.Errorf("%q: workspace\n%s\nwant\n%s", c.cwd, got, want)
		}
		if got, want := query(t, dbFile(e.home, next), "SELECT hex(step_payload) FROM steps ORDER BY idx"), fmt.Sprintf("%X\n%X", step(c.want), step("/elsewhere")); got != want {
			t.Errorf("%q: steps\n%s\nwant\n%s", c.cwd, got, want)
		}
		if got := query(t, dbFile(e.home, next), "SELECT hex(metadata) FROM steps WHERE idx = 0"); got != "0801" {
			t.Errorf("%q: an unrelated cell changed: %s", c.cwd, got)
		}
	}
	if got := query(t, dbFile(e.home, srcID), "SELECT hex(data) FROM trajectory_metadata_blob"); got != fmt.Sprintf("%X", meta(oldDir)) {
		t.Fatal("the bot's own conversation was rewritten")
	}
}

func TestAnOldFormatCopyWithoutAWorkspaceIsLeftAsItIs(t *testing.T) {
	e := newEnv(t)
	dir := newDir
	conversation(t, e.home, srcID, "")
	if _, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, &dir); err != nil {
		t.Fatal(err)
	}
	other := "bbbbbbbb-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	conversation(t, e.home, other, "CREATE TABLE trajectory_metadata_blob (id text, data blob); INSERT INTO trajectory_metadata_blob VALUES ('main', X'0A03616263');")
	next, err := e.s.CloneConversation(context.Background(), "local", nil, other, &dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := query(t, dbFile(e.home, next), "SELECT hex(data) FROM trajectory_metadata_blob"); got != "0A03616263" {
		t.Fatalf("a blob without a directory changed: %s", got)
	}
}

func TestACopyThatCannotBeMovedIsDeleted(t *testing.T) {
	e := newEnv(t)
	dir := newDir
	conversation(t, e.home, srcID, workspaceTables(oldDir)+"CREATE TRIGGER locked BEFORE UPDATE ON steps BEGIN SELECT RAISE(ABORT, 'locked by test'); END;")
	id, err := e.s.CloneConversation(context.Background(), "local", nil, srcID, &dir)
	if id != "" || err == nil || !strings.HasPrefix(err.Error(), "could not move the copied conversation `") || !strings.HasSuffix(err.Error(), "` to `"+newDir+"`") {
		t.Fatalf("%q %v", id, err)
	}
	if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "locked by test") {
		t.Fatalf("cause = %v", cause)
	}
	e.onlySourceLeft()
}

func TestAHostThatChangedWhileCopyingIsAConflictAndWritesNothingMore(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, workspaceTables(oldDir))
	e.hosts.home, e.hosts.gen = e.home, 4
	dir := newDir
	if _, err := e.s.CloneConversation(context.Background(), "box", nil, srcID, &dir); err != nil {
		t.Fatalf("over ssh: %v", err)
	}
	conflict := func(err error) bool {
		var pe *ports.PortError
		return errors.As(err, &pe) && pe.Kind == ports.PortConflict
	}
	e.remoteGen = 5
	before := names(t, e.home)
	if _, err := e.s.CloneConversation(context.Background(), "box", nil, srcID, &dir); !conflict(err) {
		t.Fatalf("a host replaced before the copy: %v", err)
	}
	if got := names(t, e.home); !reflect.DeepEqual(got, before) {
		t.Fatalf("the replaced host was written: %v", got)
	}
	e.remoteGen = 4
	e.exec.before = func(cmd string) {
		if strings.Contains(cmd, "pragma_table_info") {
			e.remoteGen = 5
		}
	}
	id, err := e.s.CloneConversation(context.Background(), "box", nil, srcID, &dir)
	if id != "" || !conflict(err) {
		t.Fatalf("a host replaced after the copy: %q %v", id, err)
	}
}

func TestAHostThatCannotBeUsedIsRefusedBeforeAnyCommand(t *testing.T) {
	for name, edit := range map[string]func(*env){
		"unknown host":      func(e *env) { e.hosts.unknown = true },
		"fence unreadable":  func(e *env) { e.hosts.fenceErr = errors.New("x") },
		"not connected":     func(e *env) { e.hosts.connected = false },
		"home not readable": func(e *env) { e.hosts.homeErr = errors.New("x") },
	} {
		e := newEnv(t)
		e.hosts.home = e.home
		edit(e)
		if _, err := e.s.CloneConversation(context.Background(), "box", nil, srcID, nil); err == nil || err.Error() != "agy home on `box` is unknown or the host is not connected" {
			t.Errorf("%s: %v", name, err)
		}
		if len(e.exec.cmds) != 0 {
			t.Errorf("%s: ran %v", name, e.exec.cmds)
		}
	}
}

func TestACopyIsMadeInTheHomeOfTheBotsIdentity(t *testing.T) {
	e := newEnv(t)
	second := filepath.Join(e.home, "second")
	e.ids.byID["local/ag2"] = ports.IdentityInfo{Name: "ag2", Kind: "agy", Env: map[string]string{"HOME": "~/second"}}
	e.ids.byID["local/cc1"] = ports.IdentityInfo{Name: "cc1", Kind: "claude", Env: map[string]string{"HOME": "~/second"}}
	conversation(t, second, srcID, "")
	for name, ok := range map[string]bool{"ag2": true, " ag2 ": true, "cc1": false, "gone": false, " ": false} {
		id, err := e.s.CloneConversation(context.Background(), "local", &name, srcID, nil)
		if (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
		if ok {
			if _, err := os.Stat(dbFile(second, id)); err != nil {
				t.Errorf("%q: %v", name, err)
			}
		}
	}
}

func (e *env) sql(text string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), text, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) register(id, bot, host string, identity *string, purpose, at string) {
	e.t.Helper()
	e.sql("INSERT INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES (?,?,?,?,?,NULL,?)", id, bot, host, identity, purpose, at)
}

func (e *env) registered() []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT id FROM agy_conversation_copies ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) onDisk(ids ...string) []string {
	e.t.Helper()
	var out []string
	for _, id := range ids {
		_, dbErr := os.Lstat(dbFile(e.home, id))
		_, brainErr := os.Lstat(filepath.Join(agyDir(e.home), "brain", id))
		if dbErr == nil || brainErr == nil {
			out = append(out, id)
		}
	}
	return out
}

func (e *env) sweep(bot *string) int {
	e.t.Helper()
	n, err := e.s.SweepCopies(context.Background(), bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestOnlyRegisteredCopiesNobodyNeedsAreRemoved(t *testing.T) {
	e := newEnv(t)
	all := []string{srcID, "base-now", "base-old", "run-1", "run-2", "run-3", "run-4", "stray", "other-old"}
	for _, id := range all {
		conversation(t, e.home, id, "")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(dbFile(e.home, "base-old")+suffix, []byte("w"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range []string{"run-1", "run-2", "run-3", "run-4"} {
		e.register(id, "ag", "local", nil, "run", fmt.Sprintf("2026-01-0%dT00:00:00.000Z", i+1))
	}
	e.register("base-now", "ag", "local", nil, "base", "2026-01-02T00:00:00.000Z")
	e.register("base-old", "ag", "local", nil, "base", "2026-01-03T00:00:00.000Z")
	e.register("other-old", "ag2", "local", nil, "base", "2026-01-01T00:00:00.000Z")
	e.sql("INSERT INTO bot_base_snapshots (bot_id, session_id, locked_at, locked_by) VALUES ('ag','base-now','2026-01-02T00:00:00.000Z','user')")
	e.sql("INSERT INTO runs (id, bot_id, state, native_session_id, started_at) VALUES ('r2','ag','running','run-2','2026-01-02T00:00:00.000Z')")
	e.sql("INSERT INTO runs (id, bot_id, state, native_session_id, resume_session_id, started_at, ended_at) VALUES ('r1','ag','stopped','run-1','run-3','2026-01-01T00:00:00.000Z','2026-01-01T01:00:00.000Z')")
	bot := "ag"
	if n := e.sweep(&bot); n != 3 {
		t.Fatalf("removed %d", n)
	}
	if got := e.onDisk(all...); !reflect.DeepEqual(got, []string{srcID, "base-now", "run-2", "run-4", "stray", "other-old"}) {
		t.Fatalf("on disk: %v", got)
	}
	for _, f := range names(t, e.home) {
		if strings.Contains(f, "base-old") {
			t.Fatalf("left %s", f)
		}
	}
	if got := e.registered(); !reflect.DeepEqual(got, []string{"base-now", "other-old", "run-2", "run-4"}) {
		t.Fatalf("registered: %v", got)
	}
	if n := e.sweep(&bot); n != 0 {
		t.Fatalf("a second sweep removed %d", n)
	}
	e.sql("UPDATE runs SET native_session_id = NULL, resume_session_id = 'run-2' WHERE id = 'r2'")
	if n := e.sweep(&bot); n != 0 {
		t.Fatalf("a run that resumes the copy still needs it: %d", n)
	}
	e.sql("UPDATE runs SET state = 'stopped', ended_at = '2026-01-05T00:00:00.000Z' WHERE id = 'r2'")
	e.sql("UPDATE bots SET deleted_at = '2026-01-06T00:00:00.000Z' WHERE id = 'ag'")
	if n := e.sweep(nil); n != 4 {
		t.Fatalf("a deleted bot needs none of its copies, and every bot is swept: %d", n)
	}
	if got := e.onDisk(all...); !reflect.DeepEqual(got, []string{srcID, "stray"}) {
		t.Fatalf("on disk: %v", got)
	}
	if got := e.registered(); got != nil {
		t.Fatalf("registered: %v", got)
	}
}

func TestARemovalThatDidNotHappenStaysRegistered(t *testing.T) {
	e := newEnv(t)
	name := "ag2"
	second := filepath.Join(e.home, "second")
	e.ids.byID["local/ag2"] = ports.IdentityInfo{Name: "ag2", Kind: "agy", Env: map[string]string{"HOME": second}}
	conversation(t, e.home, "gone", "")
	conversation(t, second, "gone-2", "")
	another := "ag3"
	third := filepath.Join(e.home, "third")
	e.ids.byID["local/ag3"] = ports.IdentityInfo{Name: "ag3", Kind: "agy", Env: map[string]string{"HOME": third}}
	conversation(t, third, "gone-3", "")
	outside := filepath.Join(e.home, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(agyDir(e.home), "brain", "linked")); err != nil {
		t.Fatal(err)
	}
	e.register("gone", "ag", "local", nil, "base", "2026-01-01T00:00:00.000Z")
	e.register("linked", "ag", "local", nil, "base", "2026-01-01T00:00:00.000Z")
	e.register("../outside", "ag", "local", nil, "base", "2026-01-01T00:00:00.000Z")
	e.register("gone-2", "ag", "local", &name, "base", "2026-01-01T00:00:00.000Z")
	e.register("gone-3", "ag", "local", &another, "base", "2026-01-01T00:00:00.000Z")
	e.register("far", "ag", "box", nil, "base", "2026-01-01T00:00:00.000Z")
	e.hosts.connected = false
	e.exec.fail = func(cmd string) error {
		if strings.Contains(cmd, "/second/") {
			return errors.New("no shell")
		}
		return nil
	}
	if n := e.sweep(nil); n != 2 {
		t.Fatalf("each account's copies are removed in its own home: %d", n)
	}
	if _, err := os.Stat(dbFile(third, "gone-3")); err == nil {
		t.Fatal("one account failing must not stop the next")
	}
	if got := e.registered(); !reflect.DeepEqual(got, []string{"far", "gone-2", "linked"}) {
		t.Fatalf("registered: %v", got)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a link was followed: %v", err)
	}
	if _, err := os.Stat(dbFile(second, "gone-2")); err != nil {
		t.Fatal(err)
	}
	e.exec.fail = nil
	if n := e.sweep(nil); n != 1 {
		t.Fatalf("the next sweep tries again: %d", n)
	}
	if got := e.registered(); !reflect.DeepEqual(got, []string{"far", "linked"}) {
		t.Fatalf("registered: %v", got)
	}
	if _, err := os.Stat(dbFile(second, "gone-2")); err == nil {
		t.Fatal("the copy in the identity's home was not removed")
	}
}

func TestRecordingACopyTwiceKeepsOneRow(t *testing.T) {
	e := newEnv(t)
	run, identity := "r1", "ag2"
	for range 2 {
		if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
			return RecordCopy(context.Background(), q, "c", "ag", "box", &identity, "run", &run)
		}); err != nil {
			t.Fatal(err)
		}
	}
	got := query(t, e.file, "SELECT group_concat(id || '/' || bot_id || '/' || host || '/' || identity || '/' || purpose || '/' || run_id) FROM agy_conversation_copies")
	if got != "c/ag/box/ag2/run/r1" {
		t.Fatal(got)
	}
}

func TestMissingDependenciesAreNamed(t *testing.T) {
	var noStore *db.CoreStore
	if _, err := New(Deps{Store: noStore, Hosts: &fakeHosts{}}); err == nil || err.Error() != "agycopy 缺依賴：Store、Exec、Identities" {
		t.Fatal(err)
	}
}
