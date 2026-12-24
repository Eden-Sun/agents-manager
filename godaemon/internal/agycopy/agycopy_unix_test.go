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
		t.Fatalf("a deleted bot past its trash retention needs none of its copies, and every bot is swept: %d", n)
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

func (e *env) cloneBase(t *testing.T, host string) string {
	t.Helper()
	ctx := context.Background()
	id, release, err := e.s.CloneRegistered(ctx, Owner{BotID: "ag", Host: host, Purpose: "base"}, srcID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Write(ctx, func(q db.CoreConn) error {
		return RecordCopy(ctx, q, id, "ag", host, nil, "base", nil)
	}); err != nil {
		t.Fatal(err)
	}
	release()
	e.sql("INSERT INTO bot_base_snapshots (bot_id, session_id, locked_at, locked_by) VALUES ('ag', ?, '2026-01-02T00:00:00.000Z', 'user')", id)
	return id
}

func TestADeletedBotKeepsItsCopiesSoRestoreFindsThem(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	id := e.cloneBase(t, "local")
	bot := "ag"
	e.sql("UPDATE bots SET deleted_at = ? WHERE id = 'ag'", db.IsoIn(0))
	if n := e.sweep(&bot); n != 0 || len(e.onDisk(id)) != 1 || len(e.registered()) != 1 {
		t.Fatalf("a deleted bot's copies stay while its trash is kept: %d %v %v", n, e.onDisk(id), e.registered())
	}
	if n := e.sweep(nil); n != 0 || len(e.onDisk(id)) != 1 {
		t.Fatalf("the orphan sweep spares a restorable bot's copies: %d", n)
	}
	e.sql("UPDATE bots SET deleted_at = NULL WHERE id = 'ag'")
	if n := e.sweep(nil); n != 0 || len(e.onDisk(id)) != 1 || len(e.registered()) != 1 {
		t.Fatalf("a restored bot keeps its copies: %d %v", n, e.onDisk(id))
	}
}

func TestAPurgedBotsCopiesGoWhenItsTrashExpires(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	id := e.cloneBase(t, "local")
	bot := "ag"
	e.sql("UPDATE bots SET deleted_at = ? WHERE id = 'ag'", db.IsoIn(-8*86400))
	if n := e.sweep(&bot); n != 1 || len(e.onDisk(id)) != 0 || e.registered() != nil {
		t.Fatalf("a purged bot's copies are removed: %d %v %v", n, e.onDisk(id), e.registered())
	}
}

func TestAPurgeOnAnOfflineHostIsRetriedWhenItReconnects(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	e.hosts.home, e.hosts.gen = e.home, 4
	id := e.cloneBase(t, "box")
	e.sql("UPDATE bots SET deleted_at = ? WHERE id = 'ag'", db.IsoIn(-8*86400))
	e.hosts.connected = false
	bot := "ag"
	if n := e.sweep(&bot); n != 0 || len(e.registered()) != 1 {
		t.Fatalf("an offline host is skipped and its copies stay registered: %d %v", n, e.registered())
	}
	e.hosts.connected = true
	if n := e.sweep(nil); n != 1 || len(e.onDisk(id)) != 0 || e.registered() != nil {
		t.Fatalf("the copies on the host go once it is back: %d %v %v", n, e.onDisk(id), e.registered())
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

func runCopyShell(t *testing.T, script string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return string(out), stderr.String(), err
}

func copyFixtures(t *testing.T, root, id string) map[string]string {
	t.Helper()
	files := map[string]string{
		filepath.Join(root, "conversations", id+".db"):      "fake db " + id,
		filepath.Join(root, "conversations", id+".db-wal"):  "fake wal " + id,
		filepath.Join(root, "conversations", id+".db-shm"):  "fake shm " + id,
		filepath.Join(root, "brain", id, "nested", "reply"): "fake brain " + id,
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func assertCopyBytes(t *testing.T, files map[string]string) {
	t.Helper()
	for path, want := range files {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, want %q, error %v", path, got, want, err)
		}
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s should be absent, error %v", path, err)
	}
}

func TestCopyCleanupRejectsLinkedParents(t *testing.T) {
	for _, part := range []string{"root", "conversations", "brain"} {
		t.Run(part, func(t *testing.T) {
			e := newEnv(t)
			root, outside := agyDir(e.home), t.TempDir()
			files := copyFixtures(t, outside, "target")
			path, dest := root, outside
			if part != "root" {
				path, dest = filepath.Join(root, part), filepath.Join(outside, part)
				other := "conversations"
				if part == other {
					other = "brain"
				}
				if err := os.Rename(filepath.Join(outside, other), filepath.Join(e.home, other)); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(e.home, other), filepath.Join(root, other)); err != nil {
					t.Fatal(err)
				}
				for name, content := range files {
					if moved, ok := strings.CutPrefix(name, filepath.Join(outside, other)+"/"); ok {
						delete(files, name)
						files[filepath.Join(root, other, moved)] = content
					}
				}
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dest, path); err != nil {
				t.Fatal(err)
			}
			out, stderr, _ := runCopyShell(t, RemoveScript(root+"/", []string{"target"}))
			if strings.Contains(out, goneMark) || strings.Count(strings.TrimSpace(stderr), "\n") != 0 || !strings.Contains(stderr, "refused") {
				t.Fatalf("stdout %q, stderr %q", out, stderr)
			}
			assertCopyBytes(t, files)
			e.register("target", "ag", "local", nil, "base", "2026-01-01T00:00:00.000Z")
			if e.sweep(nil) != 0 || !reflect.DeepEqual(e.registered(), []string{"target"}) {
				t.Fatal("refused cleanup must preserve the registration")
			}
			assertCopyBytes(t, files)
		})
	}
}

func TestCopyCleanupOnlyRemovesNamedArtifactsThroughLinkedHome(t *testing.T) {
	root := t.TempDir()
	removed := copyFixtures(t, root, "target")
	kept := copyFixtures(t, root, "other")
	linkedHome := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(filepath.Dir(root), linkedHome); err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	sentinel := filepath.Join(foreign, "outside")
	if err := os.WriteFile(sentinel, []byte("outside bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Join(root, "brain", "target", "link")); err != nil {
		t.Fatal(err)
	}
	kept[sentinel] = "outside bytes"
	out, stderr, err := runCopyShell(t, RemoveScript(filepath.Join(linkedHome, filepath.Base(root)), []string{"target", "../other"}))
	if err != nil || out != goneMark+" target\n" || stderr != "" {
		t.Fatalf("stdout %q, stderr %q, error %v", out, stderr, err)
	}
	for name := range removed {
		assertMissing(t, name)
	}
	assertMissing(t, filepath.Join(root, "brain", "target"))
	assertCopyBytes(t, kept)
}

func TestCopyCleanupAcceptsAnAbsentSide(t *testing.T) {
	for _, part := range []string{"conversations", "brain"} {
		t.Run(part, func(t *testing.T) {
			root := t.TempDir()
			copyFixtures(t, root, "target")
			if err := os.Rename(filepath.Join(root, part), filepath.Join(t.TempDir(), "elsewhere")); err != nil {
				t.Fatal(err)
			}
			out, stderr, err := runCopyShell(t, RemoveScript(root, []string{"target", "missing"}))
			if err != nil || out != goneMark+" target\n"+goneMark+" missing\n" || stderr != "" {
				t.Fatalf("stdout %q, stderr %q, error %v", out, stderr, err)
			}
			assertMissing(t, filepath.Join(root, "brain", "target"))
			assertMissing(t, filepath.Join(root, "conversations", "target.db"))
		})
	}
}

func TestCopyCleanupRejectsTerminalLinks(t *testing.T) {
	for _, part := range []string{"conversations", "brain"} {
		t.Run(part, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			local := copyFixtures(t, root, "target")
			foreign := copyFixtures(t, outside, "target")
			name := "target"
			if part == "conversations" {
				name += ".db"
			}
			link := filepath.Join(root, part, name)
			for file := range local {
				if file == link || strings.HasPrefix(file, link+"/") {
					delete(local, file)
				}
			}
			if err := os.Rename(link, filepath.Join(t.TempDir(), "spare")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, part, name), link); err != nil {
				t.Fatal(err)
			}
			out, stderr, _ := runCopyShell(t, RemoveScript(root, []string{"target"}))
			if out != "" || !strings.Contains(stderr, "refused") {
				t.Fatalf("stdout %q, stderr %q", out, stderr)
			}
			if _, err := os.Readlink(link); err != nil {
				t.Fatal(err)
			}
			assertCopyBytes(t, local)
			assertCopyBytes(t, foreign)
		})
	}
}

const cleanupRacePython = `
import os, sys
mode = os.environ["AGY_TEST_MODE"]
root = os.environ["AGY_TEST_ROOT"]
outside = os.environ["AGY_TEST_OUTSIDE"]
def race(event, args):
    if mode == "before-open":
        trigger = event == "open" and args[0] == "conversations"
    elif mode == "reappear":
        trigger = event == "os.remove" and os.path.basename(args[0]) == "target.db-shm"
    else:
        trigger = event == "os.remove" and os.path.basename(args[0]) == "target.db"
    if not trigger:
        return
    global fired
    if fired:
        return
    fired = True
    path = os.path.join(root, "conversations")
    if mode == "reappear":
        with open(os.path.join(path, "target.db"), "w") as file:
            file.write("new db contents")
    else:
        os.rename(path, path + "-old")
        if mode == "real":
            os.mkdir(path)
        else:
            os.symlink(os.path.join(outside, "conversations"), path)
fired = False
sys.addaudithook(race)
`

func TestCopyCleanupDetectsChangesDuringDeletion(t *testing.T) {
	for _, mode := range []string{"before-open", "symlink", "real", "reappear"} {
		t.Run(mode, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			copyFixtures(t, root, "target")
			foreign := copyFixtures(t, outside, "target")
			site := t.TempDir()
			if err := os.WriteFile(filepath.Join(site, "sitecustomize.py"), []byte(cleanupRacePython), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PYTHONPATH", site)
			t.Setenv("AGY_TEST_MODE", mode)
			t.Setenv("AGY_TEST_ROOT", root)
			t.Setenv("AGY_TEST_OUTSIDE", outside)
			out, stderr, _ := runCopyShell(t, RemoveScript(root, []string{"target"}))
			if out != "" || !strings.Contains(stderr, "refused") {
				t.Fatalf("stdout %q, stderr %q", out, stderr)
			}
			assertCopyBytes(t, foreign)
			path := filepath.Join(root, "conversations", "target.db")
			switch mode {
			case "real":
				assertMissing(t, path)
			case "reappear":
				assertCopyBytes(t, map[string]string{path: "new db contents"})
			default:
				assertCopyBytes(t, map[string]string{path: "fake db target"})
			}
		})
	}
}

func TestCopyCleanupRefusesWithoutPythonOrSafeOperations(t *testing.T) {
	for _, mode := range []string{"missing", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			files := copyFixtures(t, root, "target")
			want := "safe file operations are unavailable"
			if mode == "missing" {
				t.Setenv("PATH", t.TempDir())
				want = "python3 unavailable"
			} else {
				site := t.TempDir()
				if err := os.WriteFile(filepath.Join(site, "sitecustomize.py"), []byte("import os\nos.supports_fd.discard(os.listdir)\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PYTHONPATH", site)
			}
			out, stderr, err := runCopyShell(t, RemoveScript(root, []string{"target"}))
			if out != "" || err == nil || !strings.Contains(stderr, want) {
				t.Fatalf("stdout %q, stderr %q, error %v", out, stderr, err)
			}
			assertCopyBytes(t, files)
		})
	}
}

func TestCopyRollbackPreservesPreexistingDestinations(t *testing.T) {
	for _, part := range []string{"file", "empty-file", "wal", "shm", "brain"} {
		t.Run(part, func(t *testing.T) {
			e := newEnv(t)
			conversation(t, e.home, srcID, "")
			root := agyDir(e.home)
			dbPath := dbFile(e.home, "target")
			brainPath := brainFile(e.home, "target")
			keep := map[string]string{}
			switch part {
			case "brain":
				if err := os.Rename(filepath.Join(root, "brain", srcID), filepath.Join(t.TempDir(), "source-brain")); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(brainPath), 0o700); err != nil {
					t.Fatal(err)
				}
				keep[brainPath] = "existing brain"
			case "file":
				keep[dbPath] = "existing db"
			case "empty-file":
				keep[dbPath] = ""
			case "wal", "shm":
				keep[dbPath+"-"+part] = "existing " + part
			}
			for name, content := range keep {
				if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, _, err := runCopyShell(t, CloneScript(root, srcID, "target"))
			if err == nil || strings.Contains(out, cloneOK) {
				t.Fatalf("stdout %q, error %v", out, err)
			}
			assertCopyBytes(t, keep)
			if part != "file" && part != "empty-file" {
				assertMissing(t, dbPath)
			}
		})
	}
}

func TestCloneScriptVacuumIntoMustNotTargetReservedDB(t *testing.T) {
	cli, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 unavailable")
	}
	e := newEnv(t)
	wrap := t.TempDir()
	wrapper := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  case \"$a\" in\n" +
		"    \"VACUUM INTO \"*)\n" +
		"      T=${a#\"VACUUM INTO '\"}\n" +
		"      T=$(printf '%s' \"${T%\\'}\" | sed \"s/''/'/g\")\n" +
		"      if [ -e \"$T\" ] || [ -L \"$T\" ]; then echo \"Error in 2nd command line argument: output file already exists\" >&2; exit 1; fi\n" +
		"      ;;\n" +
		"  esac\n" +
		"done\n" +
		"exec " + hosts.SHQuote(cli) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrap, "sqlite3"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrap+":"+os.Getenv("PATH"))
	conversation(t, e.home, srcID, "")
	out, stderr, err := runCopyShell(t, CloneScript(agyDir(e.home), srcID, "target"))
	if err != nil || !strings.Contains(out, cloneOK) {
		t.Fatalf("stdout %q, stderr %q, error %v", out, stderr, err)
	}
	if got := query(t, dbFile(e.home, "target"), "SELECT cascade_id FROM trajectory_meta"); got != "target" {
		t.Fatalf("copied cascade_id = %q, want target", got)
	}
	if got := query(t, dbFile(e.home, srcID), "SELECT cascade_id FROM trajectory_meta"); got != srcID {
		t.Fatalf("source cascade_id = %q, want %s", got, srcID)
	}
	entries, err := os.ReadDir(filepath.Join(agyDir(e.home), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	slices.Sort(got)
	if want := []string{srcID + ".db", "target.db"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("conversations = %v, want %v", got, want)
	}
}

const brainCopyRacePython = `
import os, sys

mode = os.environ["AGY_TEST_COPY_MODE"]
target = os.environ["AGY_TEST_BRAIN"]
outside = os.environ.get("AGY_TEST_OUTSIDE")
db = os.environ.get("AGY_TEST_DB")
opened = 0

def race(event, args):
    if event != "open":
        return
    name, _, flags = args
    global opened
    if mode == "source-file-linked" and name == "t.jsonl" and not flags & os.O_WRONLY:
        source = os.environ["AGY_TEST_SOURCE_FILE"]
        os.rename(source, source + "-old")
        os.symlink(outside, source)
        return
    if mode == "target-reopened":
        if name == "target" and flags & os.O_DIRECTORY:
            os.rename(target, target + "-old")
            os.mkdir(target)
        return
    if not isinstance(name, str) or not flags & os.O_WRONLY:
        return
    name = os.path.basename(name)
    if name not in ("extra", "t.jsonl"):
        return
    opened += 1
    if mode == "target-linked":
        if opened == 1:
            os.rename(target, target + "-old")
            os.symlink(outside, target)
        return
    if mode == "collision":
        if opened == 1:
            rel = "extra" if name == "extra" else ".system_generated/t.jsonl"
            with open(os.path.join(target, rel), "w") as file:
                file.write("replacement")
        return
    if opened != 2:
        return
    if mode == "file-replaced":
        os.rename(db, db + ".own")
        with open(db, "w") as file:
            file.write("replacement")
    elif mode == "brain-replaced":
        os.rename(target, target + "-old")
        os.mkdir(target)
        with open(os.path.join(target, "reply"), "w") as file:
            file.write("replacement")
    elif mode == "parent-linked":
        parent = os.path.dirname(db)
        os.rename(parent, parent + "-old")
        os.symlink(os.path.join(outside, "conversations"), parent)
    raise SystemExit(37)
sys.addaudithook(race)
`

func brainCopyHook(t *testing.T, mode string) {
	t.Helper()
	python := t.TempDir()
	if err := os.WriteFile(filepath.Join(python, "sitecustomize.py"), []byte(brainCopyRacePython), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", python)
	t.Setenv("AGY_TEST_COPY_MODE", mode)
}

func TestCopyRollbackOnlyRemovesOwnedArtifacts(t *testing.T) {
	for _, mode := range []string{"ordinary", "file-replaced", "brain-replaced", "parent-linked"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			root := agyDir(e.home)
			conversation(t, e.home, srcID, "")
			outside := t.TempDir()
			foreign := copyFixtures(t, outside, "target")
			dbPath := dbFile(e.home, "target")
			treePath := filepath.Join(root, "brain", "target")
			t.Setenv("AGY_TEST_DB", dbPath)
			t.Setenv("AGY_TEST_BRAIN", treePath)
			t.Setenv("AGY_TEST_OUTSIDE", outside)
			extra := filepath.Join(root, "brain", srcID, "extra")
			if err := os.WriteFile(extra, []byte("extra source reply"), 0o600); err != nil {
				t.Fatal(err)
			}
			brainCopyHook(t, mode)
			out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 37 || strings.Contains(out, cloneOK) || strings.Contains(out, goneMark) {
				t.Fatalf("stdout %q, stderr %q, error %v", out, stderr, err)
			}
			switch mode {
			case "ordinary":
				assertMissing(t, dbPath)
				assertMissing(t, treePath)
			case "file-replaced":
				assertCopyBytes(t, map[string]string{dbPath: "replacement"})
			case "brain-replaced":
				assertCopyBytes(t, map[string]string{filepath.Join(treePath, "reply"): "replacement"})
			}
			assertCopyBytes(t, foreign)
		})
	}
}

const brainReservationRacePython = `
import os, sys
def race(event, args):
    if event != "os.mkdir" or args[0] != "target" or args[2] < 0:
        return
    path = os.environ["AGY_TEST_BRAIN_TARGET"]
    os.mkdir(path)
    with open(os.path.join(path, "other-reply"), "w") as file:
        file.write("existing brain")
sys.addaudithook(race)
`

func TestCopyRollbackLeavesABrainCreatedBySomeoneElse(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	root := agyDir(e.home)
	tree := filepath.Join(root, "brain", "target")
	python := t.TempDir()
	if err := os.WriteFile(filepath.Join(python, "sitecustomize.py"), []byte(brainReservationRacePython), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", python)
	t.Setenv("AGY_TEST_BRAIN_TARGET", tree)
	out, _, err := runCopyShell(t, CloneScript(root, srcID, "target"))
	if err == nil || strings.Contains(out, cloneOK) {
		t.Fatalf("stdout %q, error %v", out, err)
	}
	assertMissing(t, dbFile(e.home, "target"))
	assertCopyBytes(t, map[string]string{filepath.Join(tree, "other-reply"): "existing brain"})
}

func TestBrainCloneRejectsSourceLinks(t *testing.T) {
	for _, tc := range []struct{ name, relative string }{
		{"root", ""},
		{"nested_directory", ".system_generated"},
		{"nested_file", ".system_generated/t.jsonl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relative := tc.relative
			e := newEnv(t)
			conversation(t, e.home, srcID, "")
			root := agyDir(e.home)
			source := filepath.Join(root, "brain", srcID, relative)
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.Rename(source, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, source); err != nil {
				t.Fatal(err)
			}
			file := outside
			switch relative {
			case "":
				file = filepath.Join(outside, ".system_generated", "t.jsonl")
			case ".system_generated":
				file = filepath.Join(outside, "t.jsonl")
			}
			out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
			if err == nil || strings.Contains(out, cloneOK) {
				t.Fatalf("accepted a linked source entry: %q, stderr %q, error %v", out, stderr, err)
			}
			assertCopyBytes(t, map[string]string{file: "x"})
			assertMissing(t, dbFile(e.home, "target"))
			assertMissing(t, filepath.Join(root, "brain", "target"))
		})
	}
}

func TestBrainCloneRejectsAFileSwappedToALinkBeforeOpeningIt(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	root := agyDir(e.home)
	source := brainFile(e.home, srcID)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_TEST_BRAIN", filepath.Join(root, "brain", "target"))
	t.Setenv("AGY_TEST_OUTSIDE", outside)
	t.Setenv("AGY_TEST_SOURCE_FILE", source)
	brainCopyHook(t, "source-file-linked")
	out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
	if err == nil || strings.Contains(out, cloneOK) {
		t.Fatalf("accepted a source file replaced by a link: %q, stderr %q, error %v", out, stderr, err)
	}
	if link, err := os.Readlink(source); err != nil || link != outside {
		t.Fatalf("expected the deterministic replacement to survive: %q, %v", link, err)
	}
	assertCopyBytes(t, map[string]string{outside: "outside bytes"})
	assertMissing(t, dbFile(e.home, "target"))
	assertMissing(t, filepath.Join(root, "brain", "target"))
}

func TestBrainCloneKeepsOutputInTheOpenedDestination(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	root := agyDir(e.home)
	target := filepath.Join(root, "brain", "target")
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, ".system_generated"), 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(outside, "sentinel")
	if err := os.WriteFile(sentinel, []byte("outside bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_TEST_BRAIN", target)
	t.Setenv("AGY_TEST_OUTSIDE", outside)
	brainCopyHook(t, "target-linked")
	out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
	if err == nil || strings.Contains(out, cloneOK) {
		t.Fatalf("accepted a replaced destination: %q, stderr %q, error %v", out, stderr, err)
	}
	if link, err := os.Readlink(target); err != nil || link != outside {
		t.Fatalf("expected the deterministic replacement to survive: %q, %v", link, err)
	}
	assertCopyBytes(t, map[string]string{sentinel: "outside bytes"})
	assertMissing(t, filepath.Join(outside, ".system_generated", "t.jsonl"))
	assertMissing(t, dbFile(e.home, "target"))
}

func TestBrainCloneRejectsAReplacedDirectoryBeforeOpeningIt(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	root := agyDir(e.home)
	target := filepath.Join(root, "brain", "target")
	t.Setenv("AGY_TEST_BRAIN", target)
	brainCopyHook(t, "target-reopened")
	out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
	if err == nil || strings.Contains(out, cloneOK) {
		t.Fatalf("accepted a different destination identity: %q, stderr %q, error %v", out, stderr, err)
	}
	children, err := os.ReadDir(target)
	if err != nil || len(children) != 0 {
		t.Fatalf("replacement should remain empty: %v, %v", children, err)
	}
	assertMissing(t, dbFile(e.home, "target"))
}

func TestBrainCloneNeitherOverwritesNorRemovesAConcurrentFile(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	root := agyDir(e.home)
	target := filepath.Join(root, "brain", "target")
	t.Setenv("AGY_TEST_BRAIN", target)
	brainCopyHook(t, "collision")
	out, stderr, err := runCopyShell(t, CloneScript(root, srcID, "target"))
	assertCopyBytes(t, map[string]string{filepath.Join(target, ".system_generated", "t.jsonl"): "replacement"})
	if err == nil || strings.Contains(out, cloneOK) {
		t.Fatalf("accepted a file collision: %q, stderr %q, error %v", out, stderr, err)
	}
	assertMissing(t, dbFile(e.home, "target"))
}

func (e *env) pending() string {
	e.t.Helper()
	return query(e.t, e.file, "SELECT COALESCE(group_concat(id || '/' || bot_id || '/' || purpose || '/' || COALESCE(run_id, '-'), ' '), '') FROM agy_conversation_copies WHERE created_at = ''")
}

func TestACopyIsOnFileBeforeItIsMadeAndAnUnrecordedOneIsSweptLater(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	seen, swept := "", -1
	e.exec.before = func(cmd string) {
		if strings.Contains(cmd, "agy_copy_files clone-brain") && swept < 0 {
			seen = e.pending()
			swept = e.sweep(nil)
		}
	}
	run := "r9"
	id, release, err := e.s.CloneRegistered(context.Background(), Owner{BotID: "ag", Host: "local", Purpose: "run", RunID: &run}, srcID, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.exec.before = nil
	if seen != id+"/ag/run/r9" || swept != 0 {
		t.Fatalf("the copy must be on file, and spared, while it is made: %q swept=%d", seen, swept)
	}
	if n := e.sweep(nil); n != 0 || len(e.onDisk(id)) != 1 {
		t.Fatalf("a copy not yet recorded must be spared while its caller holds it: %d", n)
	}
	release()
	release()
	if n := e.sweep(nil); n != 1 || len(e.onDisk(id)) != 0 || e.registered() != nil {
		t.Fatalf("a copy left unrecorded is removed by the next sweep: %d %v %v", n, e.onDisk(id), e.registered())
	}
}

func TestARecordedCopyIsKeptAfterItIsReleased(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	run := "r1"
	id, release, err := e.s.CloneRegistered(context.Background(), Owner{BotID: "ag", Host: "local", Purpose: "run", RunID: &run}, srcID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		return RecordCopy(context.Background(), q, id, "ag", "local", nil, "run", &run)
	}); err != nil {
		t.Fatal(err)
	}
	release()
	if n := e.sweep(nil); n != 0 || len(e.onDisk(id)) != 1 || e.pending() != "" {
		t.Fatalf("the newest recorded run copy stays: %d %q", n, e.pending())
	}
}

func TestAFailedCopyIsRemovedOrLeftForTheSweep(t *testing.T) {
	e := newEnv(t)
	conversation(t, e.home, srcID, "")
	timedOut := errors.New("ssh timed out")
	e.exec.before = func(cmd string) {
		if strings.Contains(cmd, "agy_copy_files clone-brain") {
			if _, err := e.exec.HostExecPort.Exec(context.Background(), ports.HostFence{HostID: "local"}, cmd, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.exec.fail = func(cmd string) error {
		if strings.Contains(cmd, "agy_copy_files clone-brain") {
			return timedOut
		}
		return nil
	}
	if id, _, err := e.s.CloneRegistered(context.Background(), Owner{BotID: "ag", Host: "local", Purpose: "base"}, srcID, nil); !errors.Is(err, timedOut) || id != "" {
		t.Fatalf("%q %v", id, err)
	}
	e.onlySourceLeft()
	if got := e.registered(); got != nil {
		t.Fatalf("a copy confirmed removed is forgotten: %v", got)
	}
	e.exec.fail = func(cmd string) error { return timedOut }
	e.exec.before = func(cmd string) {
		if strings.Contains(cmd, "agy_copy_files clone-brain") {
			if _, err := e.exec.HostExecPort.Exec(context.Background(), ports.HostFence{HostID: "local"}, cmd, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, _, err := e.s.CloneRegistered(context.Background(), Owner{BotID: "ag", Host: "local", Purpose: "base"}, srcID, nil); !errors.Is(err, timedOut) {
		t.Fatal(err)
	}
	left := e.registered()
	if len(left) != 1 || len(e.onDisk(left...)) != 1 || e.pending() != left[0]+"/ag/base/-" {
		t.Fatalf("a copy that could not be removed stays on file: %v %q", left, e.pending())
	}
	e.exec.fail, e.exec.before = nil, nil
	if n := e.sweep(nil); n != 1 || len(e.onDisk(left...)) != 0 || e.registered() != nil {
		t.Fatalf("the sweep removes it once the host answers: %d", n)
	}
	e.onlySourceLeft()
}

func TestAnUnfinishedRunCopyDoesNotDisplaceTheLastRecordedOne(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"run-done", "run-half"} {
		conversation(t, e.home, id, "")
	}
	e.register("run-done", "ag", "local", nil, "run", "2026-01-01T00:00:00.000Z")
	e.register("run-half", "ag", "local", nil, "run", "")
	if n := e.sweep(nil); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if got := e.onDisk("run-done", "run-half"); !reflect.DeepEqual(got, []string{"run-done"}) {
		t.Fatalf("on disk: %v", got)
	}
	if got := e.registered(); !reflect.DeepEqual(got, []string{"run-done"}) {
		t.Fatalf("registered: %v", got)
	}
}
