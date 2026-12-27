package quota

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const quotaCacheDDL = `CREATE TABLE quota_samples (key TEXT NOT NULL, pool TEXT NOT NULL, plan TEXT NOT NULL, five_used REAL NOT NULL, five_resets_at TEXT NOT NULL, week_used REAL NOT NULL, week_resets_at TEXT NOT NULL, at TEXT NOT NULL, PRIMARY KEY (key, pool, at));
CREATE TABLE quota_cache (
  key TEXT PRIMARY KEY,
  quota_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`

func check(t *testing.T, cond bool, msg string) {
	t.Helper()
	if !cond {
		t.Error(msg)
	}
}

func equal(t *testing.T, got, want any, msg string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", msg, got, want)
	}
}

func utc(t *testing.T, s string) time.Time {
	t.Helper()
	v, ok := ParseUTC(s)
	if !ok {
		t.Fatalf("unparseable time %q", s)
	}
	return v
}

func stampIn(d time.Duration) string {
	return FormatTime(clock().Add(d))
}

func stampAt(t time.Time) string {
	return FormatTime(t)
}

func wnd(used float64, resets *string) *Window {
	return &Window{UsedPct: used, ResetsAt: resets}
}

func winAt(used float64, resets time.Time) *Window {
	return &Window{UsedPct: used, ResetsAt: strp(FormatTime(resets))}
}

func ptrF(f float64) *float64 {
	return &f
}

func sp(s string) *string {
	return &s
}

func codexQ(source string, hit *LimitHit) Quota {
	return Quota{
		FiveHour:  wnd(0, nil),
		SevenDay:  wnd(0, nil),
		LimitHit:  hit,
		UpdatedAt: NowString(),
		Source:    source,
		Host:      LocalHost,
	}
}

func plainQuota(five, seven, fable *Window) Quota {
	return Quota{FiveHour: five, SevenDay: seven, Fable: fable, UpdatedAt: NowString(), Source: "test", Host: LocalHost}
}

func jsonValue(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func wireMap(t *testing.T, q Quota, stale bool) map[string]any {
	t.Helper()
	m, err := QuotaValue(q, stale)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func snapshotStale(t *testing.T, snap map[string]any, key string) any {
	t.Helper()
	kinds, ok := snap["kinds"].(map[string]any)
	if !ok {
		t.Fatal("snapshot has no kinds")
	}
	entry, ok := kinds[key].(map[string]any)
	if !ok {
		return nil
	}
	return entry["stale"]
}

func envOf(pairs ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

type fakeIdentities struct {
	mu       sync.Mutex
	config   map[string]IdentityCfg
	shell    map[string]map[string]IdentityCfg
	detected map[string]bool
}

func newFakeIdentities() *fakeIdentities {
	return &fakeIdentities{
		config:   map[string]IdentityCfg{},
		shell:    map[string]map[string]IdentityCfg{},
		detected: map[string]bool{},
	}
}

func (f *fakeIdentities) IdentityForHost(host, name string) (IdentityCfg, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.config[name]; ok {
		return c, true
	}
	if !f.detected[host] {
		return IdentityCfg{}, false
	}
	c, ok := f.shell[host][name]
	return c, ok
}

func (f *fakeIdentities) HostToolsDetected(host string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.detected[host]
}

func (f *fakeIdentities) addConfig(c IdentityCfg) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.config[c.Name] = c
}

func (f *fakeIdentities) detect(host string, cfgs ...IdentityCfg) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detected[host] = true
	f.shell[host] = map[string]IdentityCfg{}
	for _, c := range cfgs {
		f.shell[host][c.Name] = c
	}
}

type fakeHosts struct {
	mu  sync.Mutex
	gen map[string]uint64
}

func newFakeHosts() *fakeHosts {
	return &fakeHosts{gen: map[string]uint64{}}
}

func (h *fakeHosts) IsCurrent(f *Fence) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gen[f.Host] == f.Generation
}

func (h *fakeHosts) fence(host string) *Fence {
	h.mu.Lock()
	defer h.mu.Unlock()
	return &Fence{Host: host, Generation: h.gen[host]}
}

func (h *fakeHosts) reconnect(host string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gen[host]++
}

func openQuotaDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn := "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=journal_mode(WAL)&_pragma=mmap_size(1073741824)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(quotaCacheDDL); err != nil {
		t.Fatal(err)
	}
	return db
}

type testEnv struct {
	dir   string
	db    *sql.DB
	ids   *fakeIdentities
	hosts *fakeHosts
	emits *atomic.Int64
	s     *Store
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	e := &testEnv{
		dir:   dir,
		db:    openQuotaDB(t, filepath.Join(dir, "quota.sqlite3")),
		ids:   newFakeIdentities(),
		hosts: newFakeHosts(),
		emits: new(atomic.Int64),
	}
	e.s = e.newStore()
	return e
}

func (e *testEnv) newStore() *Store {
	return NewStore(e.dir, e.ids, e.hosts, SQLCache{DB: e.db}, func(string, map[string]any) {
		e.emits.Add(1)
	})
}

func (e *testEnv) restart() *Store {
	return e.newStore()
}

func (e *testEnv) get(t *testing.T, key string) Quota {
	t.Helper()
	q, ok := e.s.Get(key)
	if !ok {
		t.Fatalf("no quota under %q", key)
	}
	return q
}

func (e *testEnv) loadCache(t *testing.T, s *Store) int {
	t.Helper()
	n, err := s.LoadCache(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func putQuota(s *Store, key string, q Quota) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotas[key] = q
}

func editQuota(s *Store, key string, edit func(q *Quota)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.quotas[key]
	edit(&q)
	s.quotas[key] = q
}

func clearQuotas(s *Store) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotas = map[string]Quota{}
}

func setStale(s *Store, key string, stale bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if stale {
		s.stale[key] = struct{}{}
	} else {
		delete(s.stale, key)
	}
}

func dbRow(t *testing.T, db *sql.DB, key string) (string, string) {
	t.Helper()
	var raw, updated string
	if err := db.QueryRow("SELECT quota_json, updated_at FROM quota_cache WHERE key = ?", key).Scan(&raw, &updated); err != nil {
		t.Fatal(err)
	}
	return raw, updated
}

func dbLimitHit(t *testing.T, db *sql.DB, key string) *LimitHit {
	t.Helper()
	raw, _ := dbRow(t, db, key)
	var q Quota
	if err := json.Unmarshal([]byte(raw), &q); err != nil {
		t.Fatal(err)
	}
	return q.LimitHit
}

func hitUntil(s *Store, key string) *string {
	q, ok := s.Get(key)
	if !ok || q.LimitHit == nil {
		return nil
	}
	return q.LimitHit.Until
}

func cloneMarks(in map[string]*GrokPctClear) map[string]*GrokPctClear {
	out := make(map[string]*GrokPctClear, len(in))
	for k, v := range in {
		c := *v
		out[k] = &c
	}
	return out
}
