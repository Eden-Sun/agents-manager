package hookinbox

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var ctx = context.Background()

const later = "2099-01-01T00:00:00.000Z"

type env struct {
	Inbox
	t     *testing.T
	raw   *sql.DB
	clock *portstest.FakeClock
}

func setup(t *testing.T) env {
	t.Helper()
	store, path := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	clock := portstest.NewFakeClock(1_790_000_000_000)
	return env{Inbox: Inbox{DB: store, Clock: clock}, t: t, raw: raw, clock: clock}
}

func (e env) now() string { return e.iso(0) }

func (e env) take(body hookrecv.HookBody, source Source, want Accepted) {
	e.t.Helper()
	got, err := e.Accept(ctx, body, source)
	if err != nil || got != want {
		e.t.Fatalf("accept = %v, %v; want %v", got, err, want)
	}
}

func (e env) count() (n int) {
	e.t.Helper()
	if err := e.raw.QueryRow("SELECT COUNT(*) FROM hook_events").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) rows(now string, limit int64, bots, events []string) []Pending {
	e.t.Helper()
	got, err := e.PendingExcluding(ctx, now, limit, bots, events)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func botsOf(rows []Pending) (out []string) {
	for _, r := range rows {
		out = append(out, r.BotID)
	}
	return out
}

func payload(t *testing.T, provider, raw, at string) hookrecv.HookBody {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	b := hookrecv.HookBody{BotID: "b1", Provider: provider, Payload: v}
	if at != "" {
		b.ReceivedAt = &at
	}
	return b
}

func stop(t *testing.T, prompt, at string) hookrecv.HookBody {
	return payload(t, "claude", fmt.Sprintf(`{"hook_event_name":"Stop","session_id":"s1","prompt_id":%q}`, prompt), at)
}

func TestTheSameEventSentTwiceIsStoredOnce(t *testing.T) {
	e := setup(t)
	b := stop(t, "p1", "2026-09-17T12:00:00.000Z")
	e.take(b, SourceHTTP, Stored)
	e.take(b, SourceHTTP, Duplicate)
	e.take(b, SourceSpool, Duplicate)
	if e.count() != 1 {
		t.Fatal(e.count())
	}
}

func TestTwoDifferentEventsAreBothStored(t *testing.T) {
	e := setup(t)
	e.take(stop(t, "p1", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	e.take(stop(t, "p2", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	e.take(stop(t, "p1", "2026-09-17T12:00:01.000Z"), SourceHTTP, Stored)
}

const at = "2026-09-27T12:30:00Z"

func tool(t *testing.T, extra string) hookrecv.HookBody {
	return payload(t, "claude", `{"hook_event_name":"PostToolUse","session_id":"s1","prompt_id":"turn-1","tool_name":"Bash",`+extra+`}`, at)
}

func twice(e env, first, second hookrecv.HookBody) {
	e.t.Helper()
	e.take(first, SourceRemote, Stored)
	e.take(first, SourceSpool, Duplicate)
	e.take(second, SourceRemote, Stored)
	e.take(second, SourceSpool, Duplicate)
}

func TestSameSecondPostToolUseIDsDoNotCollideAndRedeliveriesDedupe(t *testing.T) {
	twice(setup(t), tool(t, `"tool_use_id":"tool-use-1"`), tool(t, `"tool_use_id":"tool-use-2"`))
}

func TestSameSecondPostToolUsePayloadsWithoutIDsAreDistinguished(t *testing.T) {
	twice(setup(t), tool(t, `"tool_input":{"command":"herdr pane split"}`), tool(t, `"tool_input":{"command":"ls"}`))
}

func TestPayloadFingerprintHashesTheSortedSerdeBytes(t *testing.T) {
	key, ok := DedupeKey(tool(t, `"tool_input":{"command":"ls"}`))
	want := "claude|2026-09-27T12:30:00Z|PostToolUse|s1|turn-1|payload-sha256:003ab218490093064112ae6c992c1a48555eb6f90dd549838df3412f67b05198"
	if !ok || key != want {
		t.Fatal(key)
	}
}

func TestSameSecondRedeliveryMatchesALegacyCoarseKeyRow(t *testing.T) {
	e := setup(t)
	old := tool(t, `"tool_use_id":"legacy-tool-use"`)
	key, _ := legacyKey(old)
	raw, err := serdejson.MarshalString(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.raw.Exec("INSERT INTO hook_events (id, bot_id, provider, source, dedupe_key, body_json, received_at, attempts) VALUES ('legacy-event','b1','claude','remote',?,?,?,0)", key, raw, at); err != nil {
		t.Fatal(err)
	}
	e.take(old, SourceSpool, Duplicate)
	e.take(tool(t, `"tool_use_id":"new-tool-use"`), SourceRemote, Stored)
	if e.count() != 2 {
		t.Fatal(e.count())
	}
}

func TestSameSecondSubagentIDsDoNotCollideAndRedeliveriesDedupe(t *testing.T) {
	e := setup(t)
	for _, event := range []string{"SubagentStart", "SubagentStop"} {
		agent := func(id string) hookrecv.HookBody {
			return payload(t, "claude", fmt.Sprintf(`{"hook_event_name":%q,"session_id":"s1","prompt_id":"turn-1","agent_id":%q}`, event, id), at)
		}
		twice(e, agent("agent-1"), agent("agent-2"))
	}
	if e.count() != 4 {
		t.Fatal(e.count())
	}
}

func TestBodiesWithoutATimestampAreNeverDeduped(t *testing.T) {
	e := setup(t)
	b := stop(t, "p1", "")
	if _, ok := DedupeKey(b); ok {
		t.Fatal("key")
	}
	e.take(b, SourceHTTP, Stored)
	e.take(b, SourceHTTP, Stored)
}

func TestAFailedEventStaysPendingAndBacksOff(t *testing.T) {
	e := setup(t)
	e.take(stop(t, "p1", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	id := e.rows(e.now(), 10, nil, nil)[0].ID
	if err := e.MarkFailed(ctx, id, 1, "boom"); err != nil {
		t.Fatal(err)
	}
	if len(e.rows(e.now(), 10, nil, nil)) != 0 {
		t.Fatal("backing off")
	}
	var processed sql.NullString
	var attempts int
	var reason string
	if err := e.raw.QueryRow("SELECT processed_at, attempts, last_error FROM hook_events WHERE id=?", id).Scan(&processed, &attempts, &reason); err != nil {
		t.Fatal(err)
	}
	if processed.Valid || attempts != 1 || reason != "boom" {
		t.Fatal(processed, attempts, reason)
	}
	e.clock.Advance(time.Second)
	if len(e.rows(e.now(), 10, nil, nil)) != 1 {
		t.Fatal("due again")
	}
}

func TestAFailedRowBlocksLaterRowsOfTheSameBotOnly(t *testing.T) {
	e := setup(t)
	other := stop(t, "o1", "2026-09-17T12:00:02.000Z")
	other.BotID = "b2"
	e.take(stop(t, "a1", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	e.take(stop(t, "a2", "2026-09-17T12:00:01.000Z"), SourceHTTP, Stored)
	e.take(other, SourceHTTP, Stored)
	first := e.rows(e.now(), 10, nil, nil)
	if !slices.Equal(botsOf(first), []string{"b1", "b1", "b2"}) {
		t.Fatal(botsOf(first))
	}
	if err := e.MarkFailed(ctx, first[0].ID, 1, "boom"); err != nil {
		t.Fatal(err)
	}
	if got := botsOf(e.rows(e.now(), 10, nil, nil)); !slices.Equal(got, []string{"b2"}) {
		t.Fatal(got)
	}
	again := e.rows(later, 10, nil, nil)
	if len(again) != 3 || again[0].ID != first[0].ID || again[1].ID != first[1].ID {
		t.Fatal(again)
	}
}

func TestLastErrorDoesNotEchoAnInvalidHookBody(t *testing.T) {
	e := setup(t)
	e.take(stop(t, "bad", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	id := e.rows(e.now(), 10, nil, nil)[0].ID
	if err := e.MarkDead(ctx, id, UnparseableBodyReason); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := e.raw.QueryRow("SELECT last_error FROM hook_events WHERE id=?", id).Scan(&reason); err != nil || reason != "unparseable hook body" {
		t.Fatal(reason, err)
	}
	if len(e.rows(later, 10, nil, nil)) != 0 {
		t.Fatal("dead rows are not retried")
	}
}

func TestExcludedBotsAndEventsDoNotFillTheBatchAndKeepTheirRows(t *testing.T) {
	e := setup(t)
	for i := range 3 {
		e.take(stop(t, fmt.Sprintf("a%d", i), "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	}
	other := stop(t, "o1", "2026-09-17T12:00:03.000Z")
	other.BotID = "b2"
	e.take(other, SourceHTTP, Stored)
	if got := botsOf(e.rows(e.now(), 2, []string{"b1"}, nil)); !slices.Equal(got, []string{"b2"}) {
		t.Fatal(got)
	}
	all := e.rows(e.now(), 10, nil, nil)
	inFlight := []string{all[0].ID, all[1].ID}
	got := e.rows(e.now(), 2, nil, inFlight)
	if len(got) != 2 || got[0].ID != all[2].ID || got[1].ID != all[3].ID || len(e.rows(e.now(), 10, nil, nil)) != 4 {
		t.Fatal(got)
	}
}

func TestEventsComeOutInWriteOrder(t *testing.T) {
	e := setup(t)
	for i := range 3 {
		e.take(stop(t, fmt.Sprintf("p%d", i), "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	}
	var got []string
	for _, r := range e.rows(e.now(), 10, nil, nil) {
		b, err := hookrecv.DecodeHookBody(r.BodyJSON)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, stringField(b.Payload, "prompt_id"))
	}
	if !slices.Equal(got, []string{"p0", "p1", "p2"}) {
		t.Fatal(got)
	}
}

func TestProcessedRowsArePrunedButPendingOnesAreKept(t *testing.T) {
	e := setup(t)
	e.take(stop(t, "old", "2026-09-17T12:00:00.000Z"), SourceHTTP, Stored)
	e.take(stop(t, "new", "2026-09-17T12:00:01.000Z"), SourceHTTP, Stored)
	if err := e.MarkDone(ctx, e.rows(e.now(), 1, nil, nil)[0].ID); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(keepProcessed + time.Second)
	if err := e.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	left := e.rows(e.now(), 10, nil, nil)
	if e.count() != 1 || len(left) != 1 || !strings.Contains(left[0].BodyJSON, `"new"`) {
		t.Fatal(e.count(), left)
	}
}

func TestTheBackoffGrowsAndIsCapped(t *testing.T) {
	for attempts, secs := range map[int64]int{0: 1, 1: 1, 2: 2, 3: 4, 99: 256} {
		if got := backoff(attempts); got != time.Duration(secs)*time.Second {
			t.Error(attempts, got)
		}
	}
	if got := clip(strings.Repeat("長", 200)); got != strings.Repeat("長", 166) {
		t.Error(len(got))
	}
}

func TestCodexSameTurnNotifyAndStopShareKeyAndDedupe(t *testing.T) {
	notify := payload(t, "codex", `{"type":"agent-turn-complete","thread-id":"s-codex-1","turn-id":"turn-42"}`, "2026-10-25T12:00:00.000Z")
	stopped := payload(t, "codex", `{"hook_event_name":"Stop","session_id":"s-codex-1","turn_id":"turn-42","stop_hook_active":false}`, "2026-10-25T12:00:01.500Z")
	want := "codex|completed|9:s-codex-1:7:turn-42"
	for _, b := range []hookrecv.HookBody{notify, stopped} {
		if key, _ := DedupeKey(b); key != want {
			t.Fatal(key)
		}
	}
	for _, order := range [][]hookrecv.HookBody{{notify, stopped}, {stopped, notify}} {
		e := setup(t)
		e.take(order[0], SourceHTTP, Stored)
		e.take(order[1], SourceHTTP, Duplicate)
	}
	active := payload(t, "codex", `{"hook_event_name":"Stop","session_id":"s-codex-1","turn_id":"turn-44","stop_hook_active":true}`, "2026-10-25T12:00:03.000Z")
	if key, _ := DedupeKey(active); strings.HasPrefix(key, "codex|completed|") {
		t.Fatal(key)
	}
	missing := payload(t, "codex", `{"hook_event_name":"Stop","session_id":"s-codex-1"}`, "2026-10-25T12:00:04.000Z")
	if key, _ := DedupeKey(missing); !strings.HasPrefix(key, "codex|2026-10-25T12:00:04.000Z|Stop|") {
		t.Fatal(key)
	}
}

func TestCodexCanonicalKeyDoesNotCollideWithDelimiterInIDs(t *testing.T) {
	one := payload(t, "codex", `{"hook_event_name":"Stop","session_id":"sess|a","turn_id":"b|c"}`, "2026-10-25T12:00:00.000Z")
	two := payload(t, "codex", `{"hook_event_name":"Stop","session_id":"sess","turn_id":"a|b|c"}`, "2026-10-25T12:00:00.000Z")
	a, _ := DedupeKey(one)
	b, _ := DedupeKey(two)
	if a == b {
		t.Fatal(a)
	}
}

func TestTheSameEventAcceptedConcurrentlyIsStoredOnce(t *testing.T) {
	e := setup(t)
	body := stop(t, "p", "2026-01-01T00:00:00.000Z")
	const n = 16
	var wg sync.WaitGroup
	got := make([]Accepted, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got[i], errs[i] = e.Accept(ctx, body, Source("spool"))
		}()
	}
	close(start)
	wg.Wait()
	stored := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if got[i] == Stored {
			stored++
		}
	}
	if stored != 1 || e.count() != 1 {
		t.Fatalf("stored = %d, rows = %d", stored, e.count())
	}
}

func TestAResendAfterProcessingStillAddsNoRow(t *testing.T) {
	e := setup(t)
	b := stop(t, "p1", "2026-09-17T12:00:00.000Z")
	e.take(b, SourceHTTP, Stored)
	if err := e.MarkDone(ctx, e.rows(e.now(), 1, nil, nil)[0].ID); err != nil {
		t.Fatal(err)
	}
	e.take(b, SourceHTTP, Duplicate)
	if e.count() != 1 || len(e.rows(e.now(), 10, nil, nil)) != 0 {
		t.Fatal(e.count())
	}
}
