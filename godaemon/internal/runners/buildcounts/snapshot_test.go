package buildcounts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

func parse(t *testing.T, raw string) Build {
	t.Helper()
	b, err := ParseBuild([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSnap(t *testing.T, cfg Build) *Snapshotter {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	return &Snapshotter{Store: store, Lock: &sync.Mutex{}, Config: func() Build { return cfg }, DataDir: t.TempDir(), Home: t.TempDir(), HasHome: true}
}

func slot(t *testing.T, s *Snapshotter, holder, status string) {
	t.Helper()
	var expires any
	if status == "held" {
		expires = db.IsoIn(300)
	}
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES (?, 'tok', NULL, 'test', 'local', ?, ?, ?, ?)",
			holder, status, db.Now(), db.Now(), expires)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatusReapsExpiredHeldSlotsAndReportsTheBuildConfig(t *testing.T) {
	cfg := parse(t, "[build]\nmax_concurrent = 3\ncargo_jobs = 4\ntest_threads = 1000\nlease_ttl_secs = 60\n")
	s := newSnap(t, cfg)
	slot(t, s, "dead", "held")
	slot(t, s, "live", "held")
	slot(t, s, "queued", "waiting")
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMaxConcurrent, "")
	os.Unsetenv(envMaxConcurrent)
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	slots := v["slots"].([]any)
	if len(slots) != 2 || v["active"] != 1 {
		t.Fatal("an expired held slot is reaped before listing", slots)
	}
	for _, sl := range slots {
		if sl.(map[string]any)["holder"] == "dead" {
			t.Fatal("dead holder listed")
		}
	}
	if v["max_concurrent"] != uint64(3) || v["cargo_jobs"] != 4 || v["test_threads"] != maxTestThreads || v["lease_ttl_secs"] != int64(60) {
		t.Fatal(v)
	}
	if _, has := v["remote"]; has {
		t.Fatal("the retired remote build cell is still reported", v)
	}
}

func TestStatusWaitsForTheBuildSlotLock(t *testing.T) {
	s := newSnap(t, DefaultBuild())
	s.Lock.Lock()
	done := make(chan struct{})
	go func() {
		_, _ = s.Status(bg)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the reap must hold the build slot lock")
	case <-time.After(50 * time.Millisecond):
	}
	s.Lock.Unlock()
	<-done
}

func TestBuildConfigClampsAndRejectsLikeRust(t *testing.T) {
	if b := parse(t, "[build]\ncargo_jobs = 0\n"); b.CargoJobs != defaultCargoJobs {
		t.Fatal(b.CargoJobs)
	}
	if b := parse(t, "[build]\ncargo_jobs = 999\n"); b.CargoJobs != maxCargoJobs {
		t.Fatal(b.CargoJobs)
	}
	for _, bad := range []string{"[build]\nlease_ttl_secs = 5\n", "[build]\nlease_ttl_secs = 86401\n", "[build]\nmax_concurrent = -1\n"} {
		if _, err := ParseBuild([]byte(bad)); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	d := parse(t, "")
	if d.MaxConcurrent != 2 || d.CargoJobs != 2 || d.TestThreads != 8 || d.LeaseTTLSecs != 180 {
		t.Fatal(d)
	}
	for _, c := range []struct {
		env     string
		haveEnv bool
		file    int
		want    uint64
	}{{"18446744073709551615", true, 2, 18446744073709551615}, {"4", true, 2, 4}, {" 5 ", true, 2, 5}, {"0", true, 3, 3}, {"x", true, 3, 3}, {"", false, 0, 2}, {"9", false, 3, 3},
		{"+7", true, 2, 7}, {" +7\n", true, 2, 7}, {"+", true, 3, 3}, {"++7", true, 3, 3}, {"-7", true, 3, 3}, {"-0", true, 3, 3}, {"+0", true, 3, 3},
		{"7_0", true, 3, 3}, {"0x7", true, 3, 3}, {"7.0", true, 3, 3}, {"+18446744073709551615", true, 2, 18446744073709551615}, {"18446744073709551616", true, 3, 3}, {"+18446744073709551616", true, 3, 3},
		{"\u3000+8\u00a0", true, 3, 8}, {"\xff", true, 3, 3}} {
		if got := resolveMaxConcurrent(c.env, c.haveEnv, c.file); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestAFreshConfigKeepsTheLastGoodBuildWhenTheFileBreaks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := ConfigAt(path)
	if b := c.Fresh(); b.MaxConcurrent != defaultMaxConcurrent {
		t.Fatal("a missing file is the defaults", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\nlease_ttl_secs = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 || b.LeaseTTLSecs != defaultLeaseTTLSecs {
		t.Fatal("a broken edit keeps the last good [build]", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 1 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte(" \n\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 1 {
		t.Fatal("a blank file keeps the in-memory [build] like Rust refresh_hot_sections", b)
	}
}

func TestAnOverflowingEnvMaxConcurrentStaysPositiveInTheStatus(t *testing.T) {
	t.Setenv(envMaxConcurrent, "18446744073709551615")
	s := newSnap(t, DefaultBuild())
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v["max_concurrent"])
	if err != nil || string(raw) != "18446744073709551615" {
		t.Fatal(string(raw), err)
	}
}

func TestAHotReloadParsesTheWholeFileLikeRust(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := ConfigAt(path)
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 9\n\n[agents]\nuser_time_zone = 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal("a type error in another section fails parse_config and keeps the in-memory [build]", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 9\n\n[agents]\nuser_time_zone = \"UTC\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 9 {
		t.Fatal(b)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 9 {
		t.Fatal("a deleted file has no mtime and keeps the in-memory [build] like Rust", b)
	}
}

func TestTheLeaseTTLBoundsAreInclusive(t *testing.T) {
	for _, ok := range []int{minLeaseTTLSecs, maxLeaseTTLSecs} {
		if b := parse(t, fmt.Sprintf("[build]\nlease_ttl_secs = %d\n", ok)); b.LeaseTTLSecs != int64(ok) {
			t.Fatal(b)
		}
	}
	for _, bad := range []int{9, 86401} {
		if _, err := ParseBuild([]byte(fmt.Sprintf("[build]\nlease_ttl_secs = %d\n", bad))); err == nil {
			t.Errorf("%d must be rejected", bad)
		}
	}
}

func TestStatusListsSlotsBySinceWithNullsKept(t *testing.T) {
	s := newSnap(t, DefaultBuild())
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES
			('z-third', 't1', NULL, NULL, 'local', 'waiting', '2099-01-03T00:00:00.000Z', '2099-01-03T00:00:00.000Z', NULL),
			('m-first', 't2', 'b9', 'test', 'local', 'held', '2099-01-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z', '2099-01-01T00:05:00.000Z'),
			('a-second', 't3', NULL, 'test', 'local', 'waiting', '2099-01-02T00:00:00.000Z', '2099-01-02T00:00:00.000Z', NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := serdejson.MarshalSorted(v["slots"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"bot_id":"b9","expires_at":"2099-01-01T00:05:00.000Z","holder":"m-first","host":"local","last_seen":"2099-01-01T00:00:00.000Z","purpose":"test","since":"2099-01-01T00:00:00.000Z","status":"held"},` +
		`{"bot_id":null,"expires_at":null,"holder":"a-second","host":"local","last_seen":"2099-01-02T00:00:00.000Z","purpose":"test","since":"2099-01-02T00:00:00.000Z","status":"waiting"},` +
		`{"bot_id":null,"expires_at":null,"holder":"z-third","host":"local","last_seen":"2099-01-03T00:00:00.000Z","purpose":null,"since":"2099-01-03T00:00:00.000Z","status":"waiting"}]`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

func TestStatusReapsAHeldSlotExpiringExactlyNow(t *testing.T) {
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	defer db.SetNowFunc(func() time.Time { return at })()
	s := newSnap(t, DefaultBuild())
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES
			('edge', 't1', NULL, 'test', 'local', 'held', '2098-01-01T00:00:00.000Z', '2098-01-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z'),
			('next', 't2', NULL, 'test', 'local', 'held', '2098-01-01T00:00:00.000Z', '2098-01-01T00:00:00.000Z', '2099-01-01T00:00:00.001Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	if sl := v["slots"].([]any); len(sl) != 1 || sl[0].(map[string]any)["holder"] != "next" {
		t.Fatal("expires_at <= now is reaped, one millisecond later is kept", sl)
	}
}

func TestRetiredRemoteBuildKeysAreIgnoredSoOldConfigFilesStillLoad(t *testing.T) {
	for _, raw := range []string{
		"[build]\nmax_concurrent = 3\n[build.remote]\nenabled = true\nhost = \"h\"\nuser = \"u\"\nremote_root = \"r\"\ncargo_jobs = 4\n",
		"[build]\nmax_concurrent = 3\n[build.remote]\n[[build.remote.hosts]]\nuser = \"x\"\n",
		"[build]\nmax_concurrent = 3\n[build.remote]\nenabled = \"yes\"\nssh_port = \"x\"\n",
	} {
		b, err := ParseBuild([]byte(raw))
		if err != nil || b.MaxConcurrent != 3 {
			t.Errorf("%q: %+v %v", raw, b, err)
		}
	}
}
