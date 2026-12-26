package codexreset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type fakeHTTP struct {
	forecast map[string]any
	feed     map[string]any
	panicOn  string
}

func (f *fakeHTTP) PortMode() ports.Mode { return ports.ModeReplay }

func (f *fakeHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == f.panicOn {
		panic("fake transport panic on " + req.URL.Path)
	}
	var body any
	switch req.URL.Path {
	case "/api/forecast":
		body = f.forecast
	case "/api/feed":
		body = f.feed
	default:
		return nil, errors.New("unexpected path " + req.URL.Path)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(raw)), Request: req,
	}, nil
}

type harness struct {
	t     *testing.T
	log   *portstest.CallLog
	fs    *portstest.FakeLocalFS
	http  *fakeHTTP
	clock *portstest.FakeClock
	emits []map[string]any
	path  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	log := portstest.NewCallLog()
	h := &harness{
		t:     t,
		log:   log,
		fs:    portstest.NewFakeLocalFS(log),
		http:  &fakeHTTP{forecast: forecastAt(testNow), feed: feedOf(testNow)},
		clock: portstest.NewFakeClock(ports.UnixMillis(testNow.UnixMilli())),
		path:  filepath.Join("/data", File),
	}
	h.fs.Mkdir("/data")
	return h
}

func (h *harness) service() *Service {
	h.t.Helper()
	s, err := New(context.Background(), Deps{
		HTTP: h.http, FS: h.fs, Clock: h.clock, DataDir: "/data",
		Emit: func(_ string, payload map[string]any) { h.emits = append(h.emits, payload) },
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) tick(s *Service) error {
	return s.tick(context.Background())
}

func (h *harness) writes() []string {
	var ops []string
	for _, e := range h.log.Snapshot() {
		if e.Port == "local_fs" && (e.Method == "write_file_atomic" || e.Method == "write_file") {
			ops = append(ops, e.Method)
		}
	}
	return ops
}

func (h *harness) stored() []byte {
	h.t.Helper()
	raw, err := h.fs.ReadFile(context.Background(), h.path, 0)
	if err != nil {
		h.t.Fatalf("read snapshot file: %v", err)
	}
	return raw
}

func noticeID(t *testing.T, view any) string {
	t.Helper()
	m, ok := view.(map[string]any)
	if !ok {
		t.Fatalf("view = %T, want a snapshot map", view)
	}
	n, ok := m["notice"].(map[string]any)
	if !ok {
		return ""
	}
	id, _ := n["id"].(string)
	return id
}

func TestATickPersistsWithAtomicWriteAndARestartKeepsTheNotice(t *testing.T) {
	h := newHarness(t)
	s := h.service()
	if err := h.tick(s); err != nil {
		t.Fatalf("baseline tick: %v", err)
	}
	h.http.feed = feedOf(testNow, post("2", "signal", testNow, "Global reset later today", "https://x.com/a/status/2"))
	if err := h.tick(s); err != nil {
		t.Fatalf("change tick: %v", err)
	}
	if got := noticeID(t, s.View()); got != "2" {
		t.Fatalf("live notice = %q, want 2", got)
	}
	for _, op := range h.writes() {
		if op != "write_file_atomic" {
			t.Fatalf("snapshot written with %q, want only write_file_atomic", op)
		}
	}
	if len(h.writes()) != 2 {
		t.Fatalf("snapshot writes = %d, want one per tick", len(h.writes()))
	}

	restarted := h.service()
	if got := noticeID(t, restarted.View()); got != "2" {
		t.Fatalf("notice after restart = %q, want the persisted 2", got)
	}
	emitted := len(h.emits)
	if err := h.tick(restarted); err != nil {
		t.Fatalf("repeat tick after restart: %v", err)
	}
	if got := noticeID(t, restarted.View()); got != "2" {
		t.Fatalf("repeat after restart notice = %q, want still 2", got)
	}
	if last := h.emits[len(h.emits)-1]; noticeID(t, last) != "2" || len(h.emits) != emitted+1 {
		t.Fatalf("repeat emitted %+v, want one update still carrying notice 2", last)
	}
}

func TestAFailedAtomicWriteKeepsTheLastGoodSnapshotAndEmitsNothing(t *testing.T) {
	h := newHarness(t)
	s := h.service()
	if err := h.tick(s); err != nil {
		t.Fatalf("baseline tick: %v", err)
	}
	h.http.feed = feedOf(testNow, post("2", "signal", testNow, "Global reset later today", "https://x.com/a/status/2"))
	if err := h.tick(s); err != nil {
		t.Fatalf("change tick: %v", err)
	}
	before := h.stored()
	emitted := len(h.emits)

	h.fs.Fail("write_file_atomic", h.path, errors.New("disk full"))
	h.http.feed = feedOf(testNow, post("3", "signal", testNow, "Global reset later today", "https://x.com/a/status/3"))
	if err := h.tick(s); err == nil {
		t.Fatal("a failed write reported success")
	}
	if got := noticeID(t, s.View()); got != "2" {
		t.Fatalf("live notice after a failed write = %q, want the last good 2", got)
	}
	if len(h.emits) != emitted {
		t.Fatalf("a failed write emitted %d update(s)", len(h.emits)-emitted)
	}
	if !bytes.Equal(h.stored(), before) {
		t.Fatalf("snapshot file changed after a failed write:\n%s", h.stored())
	}
}

func TestAFetchThatPanicsFailsTheTickInsteadOfHangingTheLoop(t *testing.T) {
	h := newHarness(t)
	s := h.service()
	h.http.panicOn = "/api/feed"
	done := make(chan error, 1)
	go func() { done <- h.tick(s) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a tick whose fetch panicked reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a fetch that panicked left the tick waiting forever")
	}
	if len(h.emits) != 0 {
		t.Fatalf("a failed fetch emitted %d update(s)", len(h.emits))
	}
}

func TestRevisedWindowAfterLegacySnapshot(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	h.clock = portstest.NewFakeClock(ports.UnixMillis(now.UnixMilli()))
	h.fs.Seed(h.path, []byte(`{"initialized":true,"seen":[],"snapshot":{"source":"https://codex-reset.com/","checked_at":"2026-12-26T11:30:00.000Z","source_updated_at":"2026-12-26T11:30:00.000Z","last_reset_at":null,"upcoming":false,"latest":null,"notice":null}}`), 0600)
	s := h.service()
	if view := s.View(); view == nil || view.(map[string]any)["upcoming_window"] != nil {
		t.Fatalf("legacy view = %v", view)
	}
	h.http.feed = feedOf(now)
	f := forecastAt(now)
	h.http.forecast = f
	f["last_reset_at"] = "2026-12-25T22:49:12.000Z"
	w := map[string]any{"label": "by 4 PM PT on Dec 26", "start_at": "2026-12-25T22:49:48.000Z", "end_at": "2026-12-27T00:00:00.000Z", "time_zone": "America/Los_Angeles", "target_kind": "deadline"}
	f["official_signal"] = map[string]any{"tweet_id": "2136595292728484104", "at": "2026-12-25T22:49:48.000Z", "summary": "Second reset landing tomorrow by 4pm PST", "window": w}
	var id string
	for i, target := range []string{"2026-12-27T00:00:00.000Z", "2026-12-27T02:00:00.000Z"} {
		w["target_at"] = target
		if err := h.tick(s); err != nil {
			t.Fatal(err)
		}
		for _, view := range []map[string]any{h.emits[i], s.View().(map[string]any), h.service().View().(map[string]any)} {
			got := view["upcoming_window"].(map[string]any)
			if len(got) != 2 || got["target_at"] != target || got["kind"] != "deadline" || view["upcoming"] != true {
				t.Fatalf("view = %v", view)
			}
			notice := view["notice"].(map[string]any)
			if id == "" {
				id = notice["id"].(string)
			}
			if notice["id"] != id {
				t.Fatalf("notice changed: %v", notice)
			}
		}
	}
}
