package judge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type stubLLM struct {
	mu     sync.Mutex
	calls  int
	bodies [][]byte
	body   []byte
	err    error
}

func (s *stubLLM) PortMode() ports.Mode { return ports.ModeReplay }

func (s *stubLLM) Evaluate(_ context.Context, req ports.JudgeRequest) (ports.JudgeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.bodies = append(s.bodies, req.Body)
	if s.err != nil {
		return ports.JudgeResponse{}, s.err
	}
	return ports.JudgeResponse{Body: s.body}, nil
}

func jevAnswer(noul float64) []byte {
	return []byte(fmt.Sprintf(`{"model":"jev-1.13.0","answers":{"is_live_ui":{"type":"noul","noul":%v}},"usage":{"input_tokens":812}}`, noul))
}

type shadowView struct {
	MatchedLine  string
	Jev          *float64
	Error        *string
	ClearedAt    *string
	ComposerIdle bool
}

func rowsOf(t *testing.T, store *db.CoreStore) []shadowView {
	t.Helper()
	var out []shadowView
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT matched_line, jev_is_live_ui, error, cleared_at, composer_idle FROM judge_shadow ORDER BY rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v shadowView
			if err := rows.Scan(&v.MatchedLine, &v.Jev, &v.Error, &v.ClearedAt, &v.ComposerIdle); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newRig(t *testing.T, llm ports.JudgeLLM) (*Service, *db.CoreStore, *portstest.FakeClock) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	clock := portstest.NewFakeClock(ports.UnixMillis(time.Now().UnixMilli()))
	return New(store, llm, clock), store, clock
}

func sampleFor(run string) Sample {
	return Sample{
		BotID:       "B1",
		RunID:       run,
		ProjectID:   "P1",
		Kind:        "grok",
		MatchedLine: `low.contains("you hit your weekly limit") // ghp_abcdefghijklmnopqrstuvwxyz0123456789`,
		Screen:      "  ◆ Run: rg weekly /Users/me/project\n    screen.rs:458: low.contains(\"you hit your weekly limit\")\n❯\n",
	}
}

func cfgOn(max int64) Config {
	return Config{Enabled: true, Projects: []string{"P1"}, MaxPerHour: max, Model: "jev-1.13.0"}
}

func TestConcurrentAsksNeverExceedTheHourlyFuse(t *testing.T) {
	llm := &stubLLM{body: jevAnswer(0.07)}
	svc, store, _ := newRig(t, llm)
	const capN, concurrent = 3, 12
	cfg := cfgOn(capN)

	var passed int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := svc.Observe(context.Background(), cfg, sampleFor(fmt.Sprintf("R%d", i))); err == nil {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	if passed != capN {
		t.Fatalf("同時來 %d 個，放行的必須剛好是上限 %d 個，got %d", concurrent, capN, passed)
	}
	if llm.calls != capN {
		t.Fatalf("真的送出去的次數 = %d, want %d", llm.calls, capN)
	}
	rows := rowsOf(t, store)
	if len(rows) != capN {
		t.Fatalf("帳本列數 = %d, want %d", len(rows), capN)
	}
	for _, r := range rows {
		if r.Error != nil && *r.Error == "pending" {
			t.Fatal("問完了就要把占位列補上答案，不能留著 pending")
		}
	}
}

func TestAnAnswerIsRecordedAndLaterSettled(t *testing.T) {
	llm := &stubLLM{body: jevAnswer(0.07)}
	svc, store, clock := newRig(t, llm)
	cfg := cfgOn(60)
	if err := svc.Observe(context.Background(), cfg, sampleFor("R1")); err != nil {
		t.Fatal(err)
	}
	got := rowsOf(t, store)
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	if got[0].Jev == nil || *got[0].Jev != 0.07 {
		t.Fatalf("jev = %v", got[0].Jev)
	}
	if got[0].Error != nil || got[0].ClearedAt != nil || !got[0].ComposerIdle {
		t.Fatalf("row = %+v", got[0])
	}
	if strings.Contains(got[0].MatchedLine, "ghp_") {
		t.Fatalf("命中行存進帳本前也要遮罩：%s", got[0].MatchedLine)
	}
	if len(llm.bodies) != 1 {
		t.Fatalf("calls = %d", len(llm.bodies))
	}
	sent := string(llm.bodies[0])
	for _, bad := range []string{"ghp_", "/Users/me", "B1", "P1"} {
		if strings.Contains(sent, bad) {
			t.Fatalf("送出的 body 含 %q：%s", bad, sent)
		}
	}
	if !strings.HasPrefix(sent, `{"model":"jev-1.13.0","questions"`) {
		t.Fatalf("body 鍵序不是排序後的：%s", sent)
	}

	if err := svc.NoteCleared(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	if rowsOf(t, store)[0].ClearedAt != nil {
		t.Fatal("別的 bot 的成功回合不能蓋這一筆")
	}
	clock.Advance(time.Minute)
	if err := svc.NoteCleared(context.Background(), "B1"); err != nil {
		t.Fatal(err)
	}
	if rowsOf(t, store)[0].ClearedAt == nil {
		t.Fatal("同一顆 bot 的成功回合要蓋上 cleared_at")
	}
}

func TestOnlyRecentLimitHitsAreSettledByAClear(t *testing.T) {
	svc, store, clock := newRig(t, &stubLLM{})
	now := clock.Now()
	ago := func(d time.Duration) string { return rstime.Time{Instant: now.Add(-d)}.ISOMillis() }
	put := func(id, verdict, at, line string) {
		t.Helper()
		err := store.Write(context.Background(), func(q db.CoreConn) error {
			row := ShadowRow{ID: id, At: at, BotID: "B1", RunID: "R1", Kind: "claude", MatchedLine: line, ComposerIdle: true, RegexVerdict: verdict}
			return db.Insert(context.Background(), q, &row)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	put("fresh", "limit_hit", ago(time.Hour), "You've hit your usage limit")
	put("stale", "limit_hit", ago(clearWindow+time.Hour), "You've hit your usage limit")
	put("stuck", "stuck_queued", ago(time.Hour), "x")
	put("weekly", "limit_hit", ago(72*time.Hour), "You hit your weekly limit.")
	put("weekly_old", "limit_hit", ago(weeklyClearWindow+time.Hour), "You hit your weekly limit.")

	if err := svc.NoteCleared(context.Background(), "B1"); err != nil {
		t.Fatal(err)
	}
	cleared := map[string]bool{}
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT id, cleared_at FROM judge_shadow")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var c *string
			if err := rows.Scan(&id, &c); err != nil {
				return err
			}
			cleared[id] = c != nil
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"fresh": true, "stale": false, "stuck": false, "weekly": true, "weekly_old": false}
	for id, w := range want {
		if cleared[id] != w {
			t.Errorf("cleared(%s) = %v, want %v", id, cleared[id], w)
		}
	}
}

func TestNothingLeavesTheMachineUnlessBothSwitchesAreOn(t *testing.T) {
	cases := []Config{
		{Enabled: false, Projects: []string{"P1"}, MaxPerHour: 60},
		{Enabled: true, MaxPerHour: 60},
		{Enabled: true, Projects: []string{"someone-else"}, MaxPerHour: 60},
	}
	for _, cfg := range cases {
		llm := &stubLLM{body: jevAnswer(0.07)}
		svc, store, _ := newRig(t, llm)
		_ = svc.Observe(context.Background(), cfg, sampleFor("R1"))
		if n := len(rowsOf(t, store)); n != 0 {
			t.Fatalf("cfg %+v wrote %d rows", cfg, n)
		}
		if llm.calls != 0 {
			t.Fatalf("cfg %+v called the service %d times", cfg, llm.calls)
		}
	}
}

func TestAFailingServiceIsOneErrorRowAndNoRetry(t *testing.T) {
	llm := &stubLLM{err: errors.New("http 429")}
	svc, store, _ := newRig(t, llm)
	if err := svc.Observe(context.Background(), cfgOn(60), sampleFor("R1")); err != nil {
		t.Fatal(err)
	}
	got := rowsOf(t, store)
	if got[0].Jev != nil || got[0].Error == nil || *got[0].Error != "http 429" {
		t.Fatalf("row = %+v", got[0])
	}
	if llm.calls != 1 {
		t.Fatalf("calls = %d, want 1", llm.calls)
	}
}

func TestAnAnswerWithoutANoulIsOneErrorRow(t *testing.T) {
	llm := &stubLLM{body: []byte(`{"answers":{}}`)}
	svc, store, _ := newRig(t, llm)
	if err := svc.Observe(context.Background(), cfgOn(60), sampleFor("R1")); err != nil {
		t.Fatal(err)
	}
	got := rowsOf(t, store)
	if got[0].Error == nil || *got[0].Error != "no noul in the answer" {
		t.Fatalf("row = %+v", got[0])
	}
}
