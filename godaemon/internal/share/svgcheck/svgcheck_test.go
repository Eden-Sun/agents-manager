//go:build unix

package svgcheck

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	_ "modernc.org/sqlite"
)

type fakeEnv struct {
	mu        sync.Mutex
	files     map[string][]byte
	readErr   error
	reads     []string
	sent      map[string]bool
	remindErr error
	reminders []string
	crids     []string
}

func (f *fakeEnv) ReadOutbox(_ context.Context, _, name string, maxBytes uint64) (outbox.ShareFileRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, name)
	if f.readErr != nil {
		return outbox.ShareFileRead{}, f.readErr
	}
	data, ok := f.files[name]
	if !ok {
		return outbox.ShareFileRead{}, outbox.ErrShareNotFound
	}
	if uint64(len(data)) > maxBytes {
		return outbox.ShareFileRead{}, outbox.ErrShareTooLarge
	}
	return outbox.ShareFileRead{Name: name, Data: data, Ino: 1, MtimeNS: 2, CtimeNS: 3}, nil
}

func (f *fakeEnv) AlreadySent(_ context.Context, crid string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent[crid]
}

func (f *fakeEnv) RemindBot(_ context.Context, _, text, crid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.remindErr != nil {
		return f.remindErr
	}
	f.reminders = append(f.reminders, text)
	f.crids = append(f.crids, crid)
	f.sent[crid] = true
	return nil
}

const broken = "<svg xmlns=\"http://www.w3.org/2000/svg\"><text x=\"1\"y=\"2\"/></svg>"
const healthy = "<svg xmlns=\"http://www.w3.org/2000/svg\"><text x=\"1\" y=\"2\"/></svg>"

func newChecker(files map[string][]byte) (*Checker, *fakeEnv) {
	env := &fakeEnv{files: files, sent: map[string]bool{}}
	c := New(env, core.NewSvgTracker())
	c.Go = func(f func()) { f() }
	return c, env
}

func size(n int) *int64 {
	v := int64(n)
	return &v
}

func TestABrokenSvgGetsOneReminder(t *testing.T) {
	c, env := newChecker(map[string][]byte{"card.svg": []byte(broken)})
	if e := c.CheckFile(context.Background(), "B1", "card.svg"); e == nil {
		t.Fatal("a broken SVG is reported")
	}
	if len(env.reminders) != 1 || !strings.Contains(env.reminders[0], "圖檔 card.svg 第 1 行") {
		t.Fatalf("%v", env.reminders)
	}
	if !strings.HasPrefix(env.crids[0], "share-svg-check-") {
		t.Fatal(env.crids[0])
	}
	if e := c.CheckFile(context.Background(), "B1", "card.svg"); e == nil || len(env.reminders) != 1 {
		t.Fatal("the same version is not reminded twice")
	}
}

func TestAHealthySvgIsNotReminded(t *testing.T) {
	c, env := newChecker(map[string][]byte{"ok.svg": []byte(healthy)})
	if c.CheckFile(context.Background(), "B1", "ok.svg") != nil || len(env.reminders) != 0 {
		t.Fatal("a healthy SVG is quiet")
	}
}

func TestARegressionAfterRepairIsRemindedAgain(t *testing.T) {
	c, env := newChecker(map[string][]byte{"card.svg": []byte(broken)})
	c.CheckFile(context.Background(), "B1", "card.svg")
	env.files["card.svg"] = []byte(healthy)
	c.CheckFile(context.Background(), "B1", "card.svg")
	env.files["card.svg"] = []byte(broken)
	c.CheckFile(context.Background(), "B1", "card.svg")
	if len(env.reminders) != 2 || env.crids[0] == env.crids[1] {
		t.Fatalf("a regression after a repair is a new reminder: %v", env.crids)
	}
}

func TestInvalidUTF8IsReminded(t *testing.T) {
	data := append([]byte("<svg xmlns=\"http://www.w3.org/2000/svg\"><text>"), []byte("\xFF</text></svg>")...)
	c, env := newChecker(map[string][]byte{"u.svg": data})
	if e := c.CheckFile(context.Background(), "B1", "u.svg"); e == nil || len(env.reminders) != 1 {
		t.Fatal("raw bytes that are not UTF-8 are broken even when the lossy text is fine")
	}
}

func TestAnUnreadableFileIsForgottenAndCheckedAgain(t *testing.T) {
	c, env := newChecker(map[string][]byte{"card.svg": []byte(broken)})
	env.readErr = outbox.ErrShareUnavailable
	files := []core.SvgListFile{{Name: "card.svg", Size: size(len(broken)), Version: "v1"}}
	c.SpawnCheck("B1", files)
	if len(env.reminders) != 0 || len(env.reads) != 1 {
		t.Fatal("an unreadable file is not reminded")
	}
	env.readErr = nil
	c.SpawnCheck("B1", files)
	if len(env.reads) != 2 || len(env.reminders) != 1 {
		t.Fatalf("an unreadable file is not remembered as checked: reads %d reminders %d", len(env.reads), len(env.reminders))
	}
}

func TestATooLargeReadIsRemembered(t *testing.T) {
	c, env := newChecker(map[string][]byte{"big.svg": []byte(broken)})
	env.readErr = outbox.ErrShareTooLarge
	files := []core.SvgListFile{{Name: "big.svg", Size: size(10), Version: "v1"}}
	c.SpawnCheck("B1", files)
	c.SpawnCheck("B1", files)
	if len(env.reads) != 1 {
		t.Fatalf("a file that grew past the limit is not read again for the same version: %d", len(env.reads))
	}
}

func TestAFailedReminderIsRetried(t *testing.T) {
	c, env := newChecker(map[string][]byte{"card.svg": []byte(broken)})
	env.remindErr = errors.New("bot busy")
	files := []core.SvgListFile{{Name: "card.svg", Size: size(len(broken)), Version: "v1"}}
	c.SpawnCheck("B1", files)
	env.remindErr = nil
	c.SpawnCheck("B1", files)
	if len(env.reminders) != 1 {
		t.Fatalf("a reminder that could not be sent is retried: %d", len(env.reminders))
	}
}

func TestAlreadySentSkipsTheReminder(t *testing.T) {
	c, env := newChecker(map[string][]byte{"card.svg": []byte(broken)})
	c.CheckFile(context.Background(), "B1", "card.svg")
	c2 := New(env, core.NewSvgTracker())
	if e := c2.CheckFile(context.Background(), "B1", "card.svg"); e == nil || len(env.reminders) != 1 {
		t.Fatal("a reminder already in the turns table is not sent again after a restart")
	}
}

func TestSpawnCheckFiltersAndSkipsOversized(t *testing.T) {
	c, env := newChecker(map[string][]byte{"a.SVG": []byte(healthy), "b.txt": []byte("x"), "huge.svg": []byte(broken)})
	c.SpawnCheck("B1", []core.SvgListFile{
		{Name: "a.SVG", Size: size(len(healthy)), ModifiedAt: "t1"},
		{Name: "b.txt", Size: size(1)},
		{Name: "huge.svg", Size: size(core.SvgMaxCheckBytes + 1), Version: "v"},
	})
	if strings.Join(env.reads, ",") != "a.SVG" {
		t.Fatalf("only .svg files within the limit are read: %v", env.reads)
	}
	c.SpawnCheck("B1", []core.SvgListFile{{Name: "a.SVG", Size: size(len(healthy)), ModifiedAt: "t1"}})
	if len(env.reads) != 1 {
		t.Fatal("an unchanged version is not read again")
	}
	c.SpawnCheck("B1", []core.SvgListFile{{Name: "a.SVG", Size: size(len(healthy)), ModifiedAt: "t2"}})
	if len(env.reads) != 2 {
		t.Fatal("a new modified time is a new version")
	}
}

func TestSpawnCheckRunsInTheBackground(t *testing.T) {
	env := &fakeEnv{files: map[string][]byte{"a.svg": []byte(broken)}, sent: map[string]bool{}}
	c := New(env, core.NewSvgTracker())
	var wg sync.WaitGroup
	wg.Add(1)
	c.Go = func(f func()) {
		go func() {
			defer wg.Done()
			f()
		}()
	}
	var hook func(string, []core.SvgListFile) = c.SpawnCheck
	hook("B1", []core.SvgListFile{{Name: "a.svg", Size: size(len(broken)), Version: "v"}})
	wg.Wait()
	if len(env.reminders) != 1 {
		t.Fatal("the background run reminds the bot")
	}
	c.SpawnCheck("B1", nil)
}

func TestMapRemoteErrors(t *testing.T) {
	for in, want := range map[error]error{
		admin.ErrFileTooLarge:    outbox.ErrShareTooLarge,
		admin.ErrFileNotFound:    outbox.ErrShareNotFound,
		admin.ErrFileUnavailable: outbox.ErrShareUnavailable,
		errors.New("other"):      outbox.ErrShareUnavailable,
	} {
		if got := mapRemote(in); !errors.Is(got, want) {
			t.Fatalf("%v -> %v, want %v", in, got, want)
		}
	}
}

func TestAlreadySentReadsTheTurnsTable(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	if !AlreadySentIn(ctx, db, "x") {
		t.Fatal("a read error counts as sent so nothing is spammed")
	}
	if _, err := db.Exec("CREATE TABLE turns (client_request_id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if AlreadySentIn(ctx, db, "share-svg-check-1") {
		t.Fatal("no turn yet")
	}
	if _, err := db.Exec("INSERT INTO turns VALUES ('share-svg-check-1')"); err != nil {
		t.Fatal(err)
	}
	if !AlreadySentIn(ctx, db, "share-svg-check-1") {
		t.Fatal("a turn with this request id means sent")
	}
}

type fakeBots struct {
	host *string
	err  error
}

func (f fakeBots) HostOfBot(context.Context, string) (*string, error) { return f.host, f.err }

type fakeSites struct {
	row *admin.SiteRow
	err error
}

func (f fakeSites) ShareSiteRow(context.Context, string, bool) (*admin.SiteRow, error) {
	return f.row, f.err
}
func (fakeSites) HostConn(context.Context, string) (*admin.FencedConn, bool) { return nil, false }
func (fakeSites) LocalOutbox(string) (string, bool)                          { return "", false }
func (fakeSites) Instance() (string, bool)                                   { return "", false }
func (fakeSites) RemoteWired() error                                         { return nil }

func TestOutboxReaderRoutesBySite(t *testing.T) {
	ctx := context.Background()
	local := hosts.LocalHost
	other := "m4p"
	cases := []struct {
		name  string
		sites fakeSites
		bots  BotHosts
		want  error
	}{
		{"site lookup fails", fakeSites{err: errors.New("db down")}, fakeBots{host: &local}, outbox.ErrShareUnavailable},
		{"remote host is down", fakeSites{row: &admin.SiteRow{Host: "m4p"}}, fakeBots{host: &other}, outbox.ErrShareUnavailable},
		{"not a share bot on another host", fakeSites{}, fakeBots{host: &other}, outbox.ErrShareNotFound},
		{"bot missing", fakeSites{}, fakeBots{}, outbox.ErrShareNotFound},
		{"bot lookup fails", fakeSites{}, fakeBots{err: errors.New("db down")}, outbox.ErrShareUnavailable},
		{"no bot store", fakeSites{}, nil, outbox.ErrShareUnavailable},
		{"local file missing", fakeSites{row: &admin.SiteRow{Host: hosts.LocalHost}}, fakeBots{host: &local}, outbox.ErrShareNotFound},
	}
	for _, c := range cases {
		r := OutboxReader{Sites: c.sites, Bots: c.bots, DataDir: t.TempDir()}
		if _, err := r.ReadOutbox(ctx, "01BOT", "card.svg", 10); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}
