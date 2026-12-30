package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeConn struct {
	name      string
	connected atomic.Bool
	home      string
	calls     atomic.Int64
	mu        sync.Mutex
	scripts   []string
	exec      func(script string) ([]byte, error)
	stdin     func(script string, data []byte) ([]byte, error)
	stream    func(script string) (io.ReadCloser, error)
}

func (c *fakeConn) Name() string       { return c.name }
func (c *fakeConn) IsConnected() bool  { return c.connected.Load() }
func (c *fakeConn) RemotePath() string { return "" }
func (c *fakeConn) Home(context.Context) (string, error) {
	if c.home == "" {
		return "", errors.New("no home")
	}
	return c.home, nil
}
func (c *fakeConn) record(script string) {
	c.calls.Add(1)
	c.mu.Lock()
	c.scripts = append(c.scripts, script)
	c.mu.Unlock()
}
func (c *fakeConn) lastScript() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scripts[len(c.scripts)-1]
}
func (c *fakeConn) ExecTimeout(_ context.Context, script string, _ time.Duration) ([]byte, error) {
	c.record(script)
	return c.exec(script)
}
func (c *fakeConn) ExecStdin(_ context.Context, script string, data []byte, _ time.Duration) ([]byte, error) {
	c.record(script)
	return c.stdin(script, data)
}
func (c *fakeConn) Stream(_ context.Context, script string, _ []byte) (io.ReadCloser, error) {
	c.record(script)
	return c.stream(script)
}

type fakeEnv struct {
	host     string
	conn     *fakeConn
	instance string
	share    map[string]bool
	shareErr error
}

func (e *fakeEnv) BotHost(_ context.Context, botID string) (string, error) {
	if botID == "" {
		return "", errors.New("no bot")
	}
	return e.host, nil
}
func (e *fakeEnv) HostConn(_ context.Context, host string) (Conn, bool) {
	if e.conn == nil || host != e.conn.name {
		return nil, false
	}
	return e.conn, true
}
func (e *fakeEnv) Instance() (string, bool) { return e.instance, e.instance != "" }
func (e *fakeEnv) IsShareBot(_ context.Context, botID string) (bool, error) {
	if e.shareErr != nil {
		return false, e.shareErr
	}
	return e.share[botID], nil
}

func replyStream(b []byte) func(string) (io.ReadCloser, error) {
	return func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func lcOf(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want LcError, got %v", err)
	}
	return lc
}

func isUnreachable(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == "outbox_remote_unreachable"
}

const botID = "01BOTFAR"

func TestARemoteBotsOutboxIsListedAndDownloadedOverSSH(t *testing.T) {
	host := "outbox-box"
	png := []byte{0x89, 'P', 'N', 'G', 0, 0xff, 0x10}
	dir := "/Users/x/.config/agents-manager/outbox/" + botID
	wantDir := "D=" + shq(dir)
	conn := &fakeConn{name: host, home: "/Users/x"}
	conn.connected.Store(true)
	conn.exec = func(script string) ([]byte, error) {
		if !strings.Contains(script, wantDir) {
			t.Errorf("list script misses %s", wantDir)
		}
		return []byte("AM_OUTBOX_OK\n7 2000\t89504e4700ff10\tshot.png\nAM_OUTBOX_DONE\n"), nil
	}
	conn.stream = func(script string) (io.ReadCloser, error) {
		if !strings.Contains(script, wantDir) {
			t.Errorf("file script misses %s", wantDir)
		}
		return io.NopCloser(bytes.NewReader(append([]byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", len(png))), png...))), nil
	}
	env := &fakeEnv{host: host, conn: conn}
	v, handled, err := ListFor(context.Background(), env, botID, 0, 0)
	if err != nil || !handled || v["host"] != host || v["files"].([]Entry)[0].Name != "shot.png" {
		t.Fatalf("%v %v %v", v, handled, err)
	}
	tg, err := ResolveTarget(context.Background(), env, botID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := File(context.Background(), tg, "shot.png", false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := d.Write(rec); err != nil || rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("%d %q %v", rec.Code, rec.Header(), err)
	}
	if _, err := File(context.Background(), tg, "../etc/passwd", false); lcOf(t, err).Kind != ports.LcNotFound {
		t.Fatal(err)
	}
}

func TestRemoteOutboxDeleteUsesStdinAndReportsOffline(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 missing")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	host := "outbox-delete-box"
	dir, _ := RemoteDir(home, "", false, botID)
	nested := filepath.Join(dir, "reports")
	os.MkdirAll(nested, 0o700)
	name := "reports/one ' ; literal.txt"
	os.WriteFile(filepath.Join(dir, name), []byte("ready"), 0o600)
	elsewhere := filepath.Join(home, "outside")
	os.WriteFile(elsewhere, []byte("keep"), 0o600)
	os.Symlink(elsewhere, filepath.Join(nested, "link"))
	conn := &fakeConn{name: host, home: home}
	conn.stdin = func(script string, data []byte) ([]byte, error) {
		if strings.Contains(script, name) {
			t.Errorf("name leaked into the script")
		}
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Output()
	}
	tg := &Target{Conn: conn, Dir: dir}
	if err := Delete(context.Background(), tg, name); !isUnreachable(err) {
		t.Fatalf("offline must be explicit: %v", err)
	}
	conn.connected.Store(true)
	if err := Delete(context.Background(), tg, "reports/link"); lcOf(t, err).Kind != ports.LcBadValue {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(elsewhere); string(b) != "keep" {
		t.Fatal("followed the link")
	}
	os.Remove(filepath.Join(nested, "link"))
	if err := Delete(context.Background(), tg, name); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatal("outbox dir must stay")
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Fatal("empty parent must be removed")
	}
	lc := lcOf(t, Delete(context.Background(), tg, name))
	if lc.Kind != ports.LcNotFoundValue || lc.Body["reason"] != "outbox_file_gone" {
		t.Fatalf("%+v", lc)
	}
}

func TestAKnownDownHostAnswersUnreachableWithoutDialingSSH(t *testing.T) {
	host := "outbox-asleep"
	conn := &fakeConn{name: host, home: "/Users/x"}
	conn.exec = func(string) ([]byte, error) { return []byte("AM_OUTBOX_OK\n"), nil }
	conn.stream = replyStream(nil)
	env := &fakeEnv{host: host, conn: conn}
	v, handled, err := ListFor(context.Background(), env, botID, 0, 0)
	if err != nil || !handled || v["reason"] != "outbox_remote_unreachable" || v["host"] != host {
		t.Fatalf("%v %v", v, err)
	}
	if _, err := ResolveTarget(context.Background(), env, botID); !isUnreachable(err) {
		t.Fatalf("download must be 409 outbox_remote_unreachable: %v", err)
	}
	if conn.calls.Load() != 0 {
		t.Fatal("no ssh allowed")
	}
}

func TestATargetThatWentDownBeforeIONeverStartsSSH(t *testing.T) {
	conn := &fakeConn{name: "outbox-raced-down"}
	conn.exec = func(string) ([]byte, error) { return []byte("AM_OUTBOX_OK\n"), nil }
	conn.stream = replyStream(nil)
	tg := &Target{Conn: conn, Dir: "/remote/outbox/bot"}
	if b := List(context.Background(), tg, 0); b["reason"] != "outbox_remote_unreachable" {
		t.Fatalf("%v", b)
	}
	if _, err := File(context.Background(), tg, "report.txt", false); !isUnreachable(err) {
		t.Fatal(err)
	}
	if conn.calls.Load() != 0 {
		t.Fatal("host became known-down before I/O; no ssh is allowed")
	}
}

func TestARemoteShareBotsOutboxListingIsKeptAndNeverGarbageCollected(t *testing.T) {
	host := "outbox-share-keep"
	conn := &fakeConn{name: host, home: "/Users/x"}
	conn.connected.Store(true)
	conn.exec = func(string) ([]byte, error) {
		return []byte("AM_OUTBOX_OK\n7 2000 2100\t00\tshot.png\nAM_OUTBOX_DONE\n"), nil
	}
	env := &fakeEnv{host: host, conn: conn, share: map[string]bool{"01SHARED": true}}
	v, _, _ := ListFor(context.Background(), env, "01SHARED", 0, 0)
	f := v["files"].([]Entry)
	if v["kept"] != true || v["keep_days"] != shareKeepDays || v["ttl_secs"] != nil || f[0].ExpiresAt != nil || f[0].Name != "shot.png" || strings.Contains(conn.lastScript(), "rm -f") {
		t.Fatalf("%v", v)
	}
	v, _, _ = ListFor(context.Background(), env, "01PLAIN", 0, 0)
	if v["ttl_secs"] != uint64(outbox.TTLSecs) || v["kept"] != nil || v["files"].([]Entry)[0].ExpiresAt == nil || !strings.Contains(conn.lastScript(), "-mmin +60") || !strings.Contains(conn.lastScript(), "outbox-expired") || strings.Contains(conn.lastScript(), "-exec rm -f") {
		t.Fatalf("%v", v)
	}
	env.shareErr = errors.New("shared_bots unreadable")
	v, _, _ = ListFor(context.Background(), env, "01PLAIN", 0, 0)
	if v["kept"] != true || strings.Contains(conn.lastScript(), "rm -f") {
		t.Fatalf("unreadable share flag must not delete: %v", v)
	}
}

func TestALocalBotIsNotHandledRemotely(t *testing.T) {
	v, handled, err := ListFor(context.Background(), &fakeEnv{host: LocalHost}, botID, 0, 0)
	if v != nil || handled || err != nil {
		t.Fatal(v, handled, err)
	}
	if _, _, err := ListFor(context.Background(), &fakeEnv{host: "h"}, "", 0, 0); lcOf(t, err).Kind != ports.LcNotFound {
		t.Fatal(err)
	}
}

func TestTheOpeningLineIsReadStrictlyAndTheHeadIsSizedByTheAnnouncedLength(t *testing.T) {
	open := func(b []byte) (Opening, error) { return ReadOpening(bufioOf(b)) }
	if o, err := open([]byte("AM_OUTBOX_MISSING\n")); err != nil || o.Kind != OpeningMissing {
		t.Fatal(o, err)
	}
	if o, err := open([]byte("AM_OUTBOX_TOO_LARGE 99\n")); err != nil || o.Kind != OpeningTooLarge || o.Len != 99 {
		t.Fatal(o, err)
	}
	bad := []string{"AM_OUTBOX_TOO_LARGE x\n", "AM_OUTBOX_FILE -1\n", "AM_OUTBOX_FILE +5\n", "AM_OUTBOX_FILE 1e3\n", "AM_OUTBOX_FILE 99999999999999999999\n", "garbage\n", "AM_OUTBOX_FILE 5\nhel", "AM_OUTBOX_FILE 5\n", fmt.Sprintf("AM_OUTBOX_FILE %d\n", outbox.MaxBytes+1), strings.Repeat("x", 80)}
	for _, b := range bad {
		if _, err := open([]byte(b)); err == nil {
			t.Fatalf("%q accepted", b)
		}
	}
	for _, n := range []int{0, 1, 63, 64, 65} {
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(i % 251)
		}
		o, err := open(append([]byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", n)), data...))
		if err != nil || o.Kind != OpeningFile || o.Len != uint64(n) || !bytes.Equal(o.Head, data[:min(n, 64)]) {
			t.Fatalf("%d: %+v %v", n, o, err)
		}
	}
}

func binary(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((uint64(i) * 2654435761) >> 11)
	}
	return out
}

func replyFor(n int, body []byte) []byte {
	return append([]byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", n)), body...)
}

func hostWithReply(tag string, reply []byte) *Target {
	conn := &fakeConn{name: "stream-" + tag}
	conn.connected.Store(true)
	conn.stream = replyStream(reply)
	return &Target{Conn: conn, Dir: "/U/o"}
}

func TestARemoteDownloadStreamsBinaryContentByteForByte(t *testing.T) {
	data := binary(300000)
	d, err := File(context.Background(), hostWithReply("binary", replyFor(len(data), data)), "f.bin", false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := d.Write(rec); err != nil || rec.Header().Get("Content-Length") != fmt.Sprint(len(data)) || !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatal("remote body differs from the file", err)
	}
}

func TestRemoteSizesAtTheHeadBoundaryAreExactIncludingEmpty(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65} {
		data := binary(n)
		d, err := File(context.Background(), hostWithReply(fmt.Sprint("edge", n), replyFor(n, data)), "f.bin", false)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(d.Body)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%d bytes: %v", n, err)
		}
		d.Body.Close()
	}
}

func TestARemoteThatSendsFewerBytesThanAnnouncedFailsTheBody(t *testing.T) {
	d, err := File(context.Background(), hostWithReply("short", replyFor(100, binary(80))), "f.bin", false)
	if err != nil || d.Len != 100 {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(d.Body); err == nil {
		t.Fatal("a short file must not look complete")
	}
}

func TestBadRemoteOpeningsAreRefusedBeforeAny200(t *testing.T) {
	_, err := File(context.Background(), hostWithReply("too-large", []byte("AM_OUTBOX_TOO_LARGE 70000000\n")), "f.bin", false)
	if lc := lcOf(t, err); lc.Kind != ports.LcConflict || lc.Body["reason"] != "file_too_large" {
		t.Fatal(err)
	}
	for tag, reply := range map[string][]byte{
		"over":     []byte(fmt.Sprintf("AM_OUTBOX_FILE %d\n", outbox.MaxBytes+1)),
		"nondigit": []byte("AM_OUTBOX_FILE 1e3\n"),
		"extra":    []byte("AM_OUTBOX_FILE 5 extra\nhello"),
		"endless":  bytes.Repeat([]byte{'A'}, 200),
		"empty":    {},
	} {
		if _, err := File(context.Background(), hostWithReply(tag, reply), "f.bin", false); !isUnreachable(err) {
			t.Fatalf("%s: %v", tag, err)
		}
	}
}

func TestARemoteMissingOrWithheldFileIsNotFound(t *testing.T) {
	if _, err := File(context.Background(), hostWithReply("missing", []byte("AM_OUTBOX_MISSING\n")), "f.bin", false); lcOf(t, err).Kind != ports.LcNotFound {
		t.Fatal(err)
	}
	secret := append([]byte("SQLite format 3\x00"), make([]byte, 48)...)
	if _, err := File(context.Background(), hostWithReply("withheld", replyFor(len(secret), secret)), "f.bin", false); lcOf(t, err).Kind != ports.LcNotFound {
		t.Fatal(err)
	}
}

func TestTheDownloadSlotIsHeldWhileStreamingAndReleasedWhenTheClientGoes(t *testing.T) {
	host := "stream-slot"
	before := len(FileSlot(host))
	d, err := File(context.Background(), hostWithReply("slot", replyFor(10, binary(10))), "f.bin", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(FileSlot(host)) != before+1 {
		t.Fatal("streaming must hold one slot")
	}
	d.Body.Close()
	if len(FileSlot(host)) != before {
		t.Fatal("dropping the client must release it")
	}
}

func TestErrorsBeforeAny200ReleaseTheSlot(t *testing.T) {
	host := "stream-slot-err"
	for _, reply := range [][]byte{[]byte("AM_OUTBOX_MISSING\n"), []byte("garbage\n")} {
		File(context.Background(), hostWithReply("slot-err", reply), "f.bin", false)
		if len(FileSlot(host)) != 0 {
			t.Fatalf("%q kept a slot", reply)
		}
	}
}

type blockingStream struct{ closed chan struct{} }

func (b *blockingStream) Read([]byte) (int, error) { <-b.closed; return 0, io.ErrClosedPipe }
func (b *blockingStream) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func TestARemoteThatNeverOpensIsCutOffBeforeAny200(t *testing.T) {
	old := fileHeadTimeout
	fileHeadTimeout = 20 * time.Millisecond
	defer func() { fileHeadTimeout = old }()
	conn := &fakeConn{name: "stream-stalled-head"}
	conn.connected.Store(true)
	s := &blockingStream{closed: make(chan struct{})}
	conn.stream = func(string) (io.ReadCloser, error) { return s, nil }
	if _, err := File(context.Background(), &Target{Conn: conn, Dir: "/U/o"}, "f.bin", false); !isUnreachable(err) {
		t.Fatal(err)
	}
	select {
	case <-s.closed:
	default:
		t.Fatal("the stalled stream must be closed")
	}
}

type stallAfter struct {
	first  []byte
	closed chan struct{}
}

func (s *stallAfter) Read(p []byte) (int, error) {
	if len(s.first) > 0 {
		n := copy(p, s.first)
		s.first = s.first[n:]
		return n, nil
	}
	<-s.closed
	return 0, io.ErrClosedPipe
}
func (s *stallAfter) Close() error {
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	return nil
}

func TestABodyThatGoesIdleAfterThe200Fails(t *testing.T) {
	old := fileIdleTimeout
	fileIdleTimeout = 20 * time.Millisecond
	defer func() { fileIdleTimeout = old }()
	conn := &fakeConn{name: "stream-idle"}
	conn.connected.Store(true)
	conn.stream = func(string) (io.ReadCloser, error) {
		return &stallAfter{first: replyFor(200, binary(100)), closed: make(chan struct{})}, nil
	}
	d, err := File(context.Background(), &Target{Conn: conn, Dir: "/U/o"}, "f.bin", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(d.Body); !errors.Is(err, errIdle) {
		t.Fatalf("want idle failure, got %v", err)
	}
	d.Body.Close()
}

func TestDeleteResultsMapToTheRustErrors(t *testing.T) {
	conn := &fakeConn{name: "del"}
	conn.connected.Store(true)
	tg := &Target{Conn: conn, Dir: "/U/o"}
	for out, check := range map[string]func(error) bool{
		"deleted\n":     func(e error) bool { return e == nil },
		"gone\n":        func(e error) bool { return lcOf(t, e).Body["reason"] == "outbox_file_gone" },
		"untrusted\n":   func(e error) bool { return lcOf(t, e).Kind == ports.LcBadValue },
		"changed\n":     func(e error) bool { return lcOf(t, e).Body["reason"] == "outbox_file_changed" },
		"unavailable\n": func(e error) bool { return lcOf(t, e).Body["reason"] == "outbox_remote_delete_unavailable" },
		"failed: boom":  func(e error) bool { return lcOf(t, e).Kind == ports.LcUpstream && lcOf(t, e).Message == "boom" },
		"???":           func(e error) bool { return lcOf(t, e).Message == "remote outbox delete failed" },
	} {
		o := out
		conn.stdin = func(string, []byte) ([]byte, error) { return []byte(o), nil }
		if !check(Delete(context.Background(), tg, "a.txt")) {
			t.Fatalf("%q", out)
		}
	}
	if lcOf(t, Delete(context.Background(), tg, "../x")).Kind != ports.LcBadValue {
		t.Fatal("unsafe name must be invalid")
	}
	conn.stdin = func(string, []byte) ([]byte, error) { return nil, errors.New("ssh down") }
	if !isUnreachable(Delete(context.Background(), tg, "a.txt")) {
		t.Fatal("ssh failure must be unreachable")
	}
}
