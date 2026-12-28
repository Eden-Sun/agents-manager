package agyimages

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const collectionPNG = "\x89PNG\r\n\x1a\nmockup-bytes"

type collectionIdentity struct{ home string }

func (i collectionIdentity) LocalHome() string { return i.home }
func (collectionIdentity) ForHost(context.Context, string, string) *ports.IdentityInfo {
	return nil
}

type collectionFS struct {
	ports.LocalFS
	removed []string
}

func (f *collectionFS) Remove(ctx context.Context, path string) error {
	f.removed = append(f.removed, path)
	return f.LocalFS.Remove(ctx, path)
}

type collectionFixture struct {
	t       *testing.T
	d       Deps
	raw     *sql.DB
	files   *collectionFS
	clock   *portstest.FakeClock
	brain   string
	emitted []db.Message
}

func newCollectionFixture(t *testing.T, turnState string) *collectionFixture {
	t.Helper()
	ctx := context.Background()
	store, path := testdb.ShadowStore(t, seed+turnSQL("turn", turnState)+`
INSERT INTO runs (id,bot_id,state,agent_status,native_session_id,started_at)
VALUES ('r','b1','running','idle','img-session','2026-11-26T00:00:00.000Z');
UPDATE turns SET run_id='r' WHERE id='turn';
`)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	home := t.TempDir()
	f := &collectionFixture{t: t, raw: raw, files: &collectionFS{LocalFS: localfs.New()},
		clock: portstest.NewFakeClock(time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC).UnixMilli()),
		brain: filepath.Join(home, ".gemini", "antigravity-cli", "brain", "img-session")}
	t.Cleanup(db.SetNowFunc(f.clock.Now))
	if err := os.MkdirAll(f.brain, 0o700); err != nil {
		t.Fatal(err)
	}
	f.writeBrain("old.png", "\x89PNG\r\n\x1a\nold-render")
	f.d = Deps{
		Store: store, Files: f.files, Exec: portstest.NewFakeHostExecPort(portstest.NewCallLog()), Clock: f.clock,
		Identities: collectionIdentity{home: home}, DataDir: t.TempDir(),
		Bind: runwire.StartingSends{}.BindAttachmentsTx,
		Emit: func(_ context.Context, bot ports.BotID, msg db.Message) {
			if bot != "b1" {
				t.Fatalf("emitted for %s, want b1", bot)
			}
			f.emitted = append(f.emitted, msg)
		},
	}
	f.d.Hosts = localCollectionHosts{}
	if err := f.service().Begin(ctx, "b1", "turn", "c-b1"); err != nil {
		t.Fatal(err)
	}
	return f
}

type localCollectionHosts struct{}

func (localCollectionHosts) Fence(context.Context, string) (*ports.HostFence, error) {
	return nil, errors.New("unexpected host fence")
}
func (localCollectionHosts) Connected(context.Context, ports.HostFence) bool { return false }
func (localCollectionHosts) Home(context.Context, ports.HostFence) (string, error) {
	return "", errors.New("unexpected host home")
}
func (localCollectionHosts) RemotePath(context.Context, ports.HostFence) string { return "" }

func (f *collectionFixture) service() *Service {
	f.t.Helper()
	s, err := New(f.d)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *collectionFixture) writeBrain(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brain, name), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *collectionFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.raw.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *collectionFixture) scalar(query string) string {
	f.t.Helper()
	var got string
	if err := f.raw.QueryRow(query).Scan(&got); err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *collectionFixture) run(s *Service) {
	CollectDue(context.Background(), s.conn, f.clock.Now, s.collect)
}

func (f *collectionFixture) wantImageCollected() string {
	f.t.Helper()
	if got := f.scalar(`SELECT m.role||'/'||m.source||'/'||a.name||'/'||a.state||'/'||a.mime
		FROM messages m JOIN attachments a ON m.id=a.message_id JOIN agy_images i ON i.attachment_id=a.id
		WHERE i.turn_id='turn'`); got != "assistant/system/mockup.png/ready/image/png" {
		f.t.Fatalf("bound image = %s", got)
	}
	if len(f.emitted) != 1 || f.emitted[0].ID != f.scalar("SELECT message_id FROM attachments") {
		f.t.Fatalf("emitted messages = %+v", f.emitted)
	}
	path := f.scalar("SELECT local_path FROM attachments")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) || !strings.HasPrefix(entries[0].Name(), "agy-") || filepath.Ext(path) != ".png" {
		f.t.Fatalf("attachment directory = %v, %v", entries, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != collectionPNG {
		f.t.Fatalf("attachment = %q, %v", got, err)
	}
	return path
}

func TestAgyCollectionSnapshotsAnActiveTurnAndDoesNotRepostAfterRestart(t *testing.T) {
	f := newCollectionFixture(t, "in_flight")
	if got := f.scalar("SELECT state||'/'||before_json FROM agy_image_marks"); got != `open/["old.png"]` {
		t.Fatalf("snapshot = %s", got)
	}
	f.writeBrain("mockup.png", collectionPNG)
	f.exec("UPDATE turns SET status='completed' WHERE id='turn'")
	f.run(f.service())
	path := f.wantImageCollected()
	if got := f.scalar("SELECT state FROM agy_image_marks WHERE turn_id='turn'"); got != "done" {
		t.Fatalf("mark = %s", got)
	}

	restarted := f.service()
	f.run(restarted)
	f.exec(turnSQL("new-turn", "in_flight"))
	if err := restarted.Begin(context.Background(), "b1", "new-turn", "c-b1"); err != nil {
		t.Fatal(err)
	}
	f.writeBrain("another-name.png", collectionPNG)
	f.exec("UPDATE turns SET status='completed' WHERE id='new-turn'")
	f.run(restarted)
	if got := f.scalar("SELECT count(*)||'/'||(SELECT count(*) FROM attachments) FROM messages"); got != "1/1" || len(f.emitted) != 1 {
		t.Fatalf("after restart messages/attachments = %s, emitted = %d", got, len(f.emitted))
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != collectionPNG {
		t.Fatalf("original attachment = %q, %v", got, err)
	}
}

func TestAFailedAgyImageTransactionRemovesItsFileAndCanRetry(t *testing.T) {
	f := newCollectionFixture(t, "in_flight")
	f.writeBrain("mockup.png", collectionPNG)
	f.exec("UPDATE turns SET status='completed' WHERE id='turn'")
	f.exec("CREATE TRIGGER fail_agy_images BEFORE INSERT ON agy_images BEGIN SELECT RAISE(ABORT, 'injected'); END")
	s := f.service()
	f.run(s)
	if got := f.scalar("SELECT (SELECT count(*) FROM attachments)||'/'||(SELECT count(*) FROM messages)||'/'||(SELECT count(*) FROM agy_images)"); got != "0/0/0" || len(f.emitted) != 0 {
		t.Fatalf("rollback counts = %s, emitted = %d", got, len(f.emitted))
	}
	dir := filepath.Join(f.d.DataDir, "attachments", "b1")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 || len(f.files.removed) != 1 || filepath.Dir(f.files.removed[0]) != dir {
		t.Fatalf("rollback files = %v, %v, remove calls = %q", entries, err, f.files.removed)
	}
	if got := f.scalar("SELECT state||'/'||attempts||'/'||next_at FROM agy_image_marks"); got != "open/1/2026-11-26T01:00:30.000Z" {
		t.Fatalf("deferred mark = %s", got)
	}
	f.exec("DROP TRIGGER fail_agy_images")
	f.clock.Advance(30 * time.Second)
	f.run(s)
	f.wantImageCollected()
}

type failedAgyAttachmentLookup struct{ db.CoreConn }

func (failedAgyAttachmentLookup) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, errors.New("cannot determine whether commit succeeded")
}

func TestAgyImageCleanupOnlyUnlinksAfterAConfirmedAbsentRow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		committed  bool
		lookupLost bool
	}{
		{name: "TheAttachmentRowWasCommitted", committed: true},
		{name: "TheLookupCouldNotDetermineTheOutcome", lookupLost: true},
		{name: "NoAttachmentRowWasCommitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCollectionFixture(t, "in_flight")
			s := f.service()
			path := filepath.Join(f.d.DataDir, "agy.png")
			if err := os.WriteFile(path, []byte(collectionPNG), 0o600); err != nil {
				t.Fatal(err)
			}
			placed := []placedImage{{
				file:   start.Attachment{ID: "placed", Name: "agy.png", Mime: "image/png", Size: int64(len(collectionPNG)), Path: "/agent/agy.png"},
				sha256: "fixture-hash", local: path,
			}}
			if tc.committed {
				mark := Mark{TurnID: "turn", BotID: "b1", Host: "local"}
				if _, err := s.store(context.Background(), mark, "c-b1", "collected", placed); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lookupLost {
				s.conn = failedAgyAttachmentLookup{}
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			s.discard(ctx, placed)
			got, err := os.ReadFile(path)
			if tc.committed || tc.lookupLost {
				if err != nil || string(got) != collectionPNG || len(f.files.removed) != 0 {
					t.Fatalf("protected file = %q, %v, remove calls = %q", got, err, f.files.removed)
				}
			} else if !errors.Is(err, os.ErrNotExist) || !reflect.DeepEqual(f.files.removed, []string{path}) {
				t.Fatalf("absent-row file = %q, %v, remove calls = %q", got, err, f.files.removed)
			}
		})
	}
}

type imageFetchExec struct {
	ports.HostExecPort
	run func(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error)
}

func (e imageFetchExec) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	return e.run(ctx, fence, cmd, stdin)
}

func TestRemoteAgyImageFetchBoundsFilesBytesAndTime(t *testing.T) {
	ctx := context.Background()
	fence := ports.HostFence{HostID: "test-remote", Generation: 3}
	calls := 0
	exec := imageFetchExec{run: func(ctx context.Context, got ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
		calls++
		if got != fence || stdin != nil || !strings.HasPrefix(cmd, "cd '/remote/home/.gemini/antigravity-cli/brain/img-session'") {
			t.Fatalf("remote fetch = %+v, %q, %q", got, cmd, stdin)
		}
		if budget, ok := ports.ExecBudget(ctx); !ok || budget != 120*time.Second {
			t.Fatalf("remote fetch budget = %v, %v", budget, ok)
		}
		if limit, ok := ports.ExecOutputLimit(ctx); !ok || limit != 4<<30 {
			t.Fatalf("remote output limit = %d, %v", limit, ok)
		}
		if strings.Count(cmd, `-le 10485760`) != 16 || !strings.Contains(cmd, "./img-15.png") || strings.Contains(cmd, "./img-16.png") {
			t.Fatalf("unexpected bounds in fetch: %s", cmd)
		}
		return ports.ExecResult{Stdout: "@@0 10485761\n"}, nil
	}}
	s := &Service{d: Deps{Exec: exec}}
	at := site{s: s, host: fence.HostID, fence: fence, home: "/remote/home"}
	fresh := Snapshot{}
	for i := 0; i < 17; i++ {
		fresh[fmt.Sprintf("img-%02d.png", i)] = struct{}{}
	}
	out, err := at.gather(ctx, "img-session", fresh, nil)
	if err != nil || calls != 1 || out.TooLarge != 1 || out.OverLimit != 1 || len(out.Images) != 0 {
		t.Fatalf("fetch result = %+v, %v, calls = %d", out, err, calls)
	}
}

func TestRemoteAgyImageFetchFiltersImagesBeforeCapping(t *testing.T) {
	ctx := context.Background()
	fence := ports.HostFence{HostID: "test-remote", Generation: 3}
	pngs := []string{
		collectionPNG + "-0",
		collectionPNG + "-1",
		collectionPNG + "-2",
	}
	calls := 0
	exec := imageFetchExec{run: func(_ context.Context, _ ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
		calls++
		if strings.Contains(cmd, ".txt") {
			t.Fatalf("non-image file fetched over remote: %s", cmd)
		}
		var b strings.Builder
		for i, body := range pngs {
			fmt.Fprintf(&b, "@@%d %d\n%s\n", i, len(body), base64.StdEncoding.EncodeToString([]byte(body)))
		}
		return ports.ExecResult{Stdout: b.String()}, nil
	}}
	s := &Service{d: Deps{Exec: exec}}
	at := site{s: s, host: fence.HostID, fence: fence, home: "/remote/home"}
	fresh := Snapshot{}
	for i := 0; i < 20; i++ {
		fresh[fmt.Sprintf("a-%02d.txt", i)] = struct{}{}
	}
	for i := 0; i < 3; i++ {
		fresh[fmt.Sprintf("z-%02d.png", i)] = struct{}{}
	}
	out, err := at.gather(ctx, "img-session", fresh, nil)
	if err != nil || calls != 1 || len(out.Images) != 3 || out.OverLimit != 0 {
		t.Fatalf("fetch result = %+v, %v, calls = %d", out, err, calls)
	}
	onlyText := Snapshot{"a.txt": {}, "b.md": {}}
	out, err = at.gather(ctx, "img-session", onlyText, nil)
	if err != nil || calls != 1 || len(out.Images) != 0 || out.OverLimit != 0 {
		t.Fatalf("non-image-only result = %+v, %v, calls = %d", out, err, calls)
	}
}
