package shadow

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestIDMapLearnsNewIDsFromParallelBodiesAndRewritesBothWays(t *testing.T) {
	var m IDMap
	exp := `{"claim":{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD","line":"main"},"items":[{"id":"01M9G2DGJ295VF0P72TS21PN7P"}],"project_id":"01M9G2BZ3EZN72ATS79Z6PYT0S"}`
	act := `{"claim":{"id":"01M9G2DGE5AAAAAAAAAAAAAAAA","line":"main"},"items":[{"id":"01M9G2DGJ4TRF32EDHJPZ4QNWH"}],"project_id":"01M9G2BZ3EZN72ATS79Z6PYT0S"}`
	m.Learn([]byte(exp), []byte(act))
	m.Learn([]byte(`{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`), []byte(`{"id":"01M9G2DGE7BBBBBBBBBBBBBBBB"}`))
	if got := m.Forward("/api/projects/p/lineage/claim/01M9G2DGE2PX5CJ7G8H2SWW0VD/abandon"); got != "/api/projects/p/lineage/claim/01M9G2DGE5AAAAAAAAAAAAAAAA/abandon" {
		t.Fatalf("forward path = %s", got)
	}
	rev := m.Reverse()
	if len(rev) != 2 || rev["01M9G2DGJ4TRF32EDHJPZ4QNWH"] != "01M9G2DGJ295VF0P72TS21PN7P" {
		t.Fatalf("reverse = %v", rev)
	}
	if got := replaceIDs(act, rev); got != exp {
		t.Fatalf("reverse rewrite = %s", got)
	}
	m.Learn([]byte(`{"text":"hello","n":1}`), []byte(`not json`))
	if len(m.Reverse()) != 2 {
		t.Fatal("non-ULID or unparsable bodies must not add mappings")
	}
}

func TestWSOutAfterHerdrSnapshotIsNotAttributedToTheNextRequest(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	b := &Bundle{Trace: []TraceEntry{
		{Seq: 1, Kind: "herdr_read", Raw: raw(`{"method":"session.snapshot","ok":true}`)},
		{Seq: 2, Kind: "ws_out", TSMs: 1000, Raw: raw(`{"ws_seq":1,"event_kind":"project_changed","data":{}}`)},
		{Seq: 3, Kind: "ws_out", TSMs: 1001, Raw: raw(`{"ws_seq":2,"event_kind":"draft_updated","data":{}}`)},
		{Seq: 4, Kind: "herdr_read", Raw: raw(`{"method":"agent.list","ok":true}`)},
		{Seq: 5, Kind: "herdr_read", Raw: raw(`{"method":"session.snapshot","ok":true}`)},
		{Seq: 5, Kind: "ws_out", TSMs: 1002, Raw: raw(`{"ws_seq":3,"event_kind":"ledger_updated","data":{}}`)},
	}}
	evs, err := b.WSOuts()
	if err != nil {
		t.Fatal(err)
	}
	http := []CapturedHTTP{{Seq: 6, TSMs: 1010}}
	want := []bool{false, true, true}
	for i, ev := range evs {
		if _, ok := attributedHTTPWindow(ev, http); ok != want[i] {
			t.Fatalf("%s attributed=%v, want %v", ev.EventKind, ok, want[i])
		}
	}
}

func TestIDMapOnlyPairsDistinctULIDsAtTheSamePosition(t *testing.T) {
	cases := []struct{ name, exp, act string }{
		{"array lengths differ", `{"ids":["01M9G2DGE2PX5CJ7G8H2SWW0VD","01M9G2DGJ295VF0P72TS21PN7P"]}`, `{"ids":["01M9G2DGE5AAAAAAAAAAAAAAAA"]}`},
		{"actual is not a string", `{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`, `{"id":5}`},
		{"same ULID on both sides", `{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`, `{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`},
		{"not ULIDs", `{"name":"alpha"}`, `{"name":"beta"}`},
		{"actual is not a ULID", `{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`, `{"id":"not-a-ulid-but-26-chars-ok"}`},
		{"expected is not a ULID", `{"id":"not-a-ulid-but-26-chars-ok"}`, `{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`},
		{"actual object where an array was", `{"ids":["01M9G2DGE2PX5CJ7G8H2SWW0VD"]}`, `{"ids":{"0":"01M9G2DGE5AAAAAAAAAAAAAAAA"}}`},
	}
	for _, c := range cases {
		var m IDMap
		m.Learn([]byte(c.exp), []byte(c.act))
		if got := m.Reverse(); len(got) != 0 {
			t.Errorf("%s: learned %v", c.name, got)
		}
	}
}

func TestOnlyMatchingStatusesWithARecordedBodyTeachIDs(t *testing.T) {
	body := json.RawMessage(`{"id":"01M9G2DGE2PX5CJ7G8H2SWW0VD"}`)
	if !learnsIDs("POST", 200, 200, body) {
		t.Fatal("same status with a recorded body must teach ids")
	}
	if learnsIDs("GET", 200, 200, body) || learnsIDs("HEAD", 200, 200, body) {
		t.Fatal("a read cannot create ids")
	}
	if learnsIDs("POST", 200, 404, body) || learnsIDs("POST", 404, 200, body) {
		t.Fatal("a status mismatch must not teach ids")
	}
	if learnsIDs("POST", 200, 200, json.RawMessage(`{"omitted":true,"reason":"stream"}`)) {
		t.Fatal("an omitted body must not teach ids")
	}
}

func TestSnapshotRuleYieldsToTheRecordedRequestStart(t *testing.T) {
	http := []CapturedHTTP{{Seq: 9, TSMs: 9000, StartedMS: 1000}}
	if _, ok := attributedHTTPWindow(WSOutEntry{TraceSeq: 3, TSMs: 1500, Reconcile: true}, http); !ok {
		t.Fatal("an event inside the request must stay attributed even after a snapshot or a long request")
	}
	if _, ok := attributedHTTPWindow(WSOutEntry{TraceSeq: 3, TSMs: 999}, http); ok {
		t.Fatal("an event before the request started is not the request's")
	}
}

func TestIDMapNeverPairsIDsThatAlreadyExisted(t *testing.T) {
	const a, b, fresh = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P", "01M9G2DGE5AAAAAAAAAAAAAAAA"
	body := func(id string) []byte { return []byte(`{"id":"` + id + `"}`) }
	var m IDMap
	m.Fix(map[string]bool{a: true, b: true})
	m.Learn(body(a), body(b))
	m.Learn(body(fresh), body(b))
	m.Learn(body(a), body(fresh))
	if got := m.Reverse(); len(got) != 0 {
		t.Fatalf("learned an existing id: %v", got)
	}
	var same IDMap
	same.Learn(body(a), body(a))
	same.Learn(body(a), body(b))
	same.Learn(body(b), body(a))
	if got := same.Reverse(); len(got) != 0 {
		t.Fatalf("an id both sides agreed on was remapped: %v", got)
	}
}

func TestInitialTimestampsAreComparedExactly(t *testing.T) {
	const old, wrong = "2026-12-12T04:00:00.100Z", "2026-12-12T04:00:00.200Z"
	win := TimeWindow{Seq: 1, StartMS: 1797047999000, EndMS: 1797048001000}
	diff := func(initial map[string]bool) int {
		return DiffHTTP([]CapturedHTTP{{
			Seq: 1, Method: "GET", RouteOwnedByGo: true, RoutePattern: "GET /api/projects/{id}/ledger", Window: win,
			ExpectedStatus: 200, ActualStatus: 200,
			ExpectedBody: json.RawMessage(`{"items":[{"created_at":"` + old + `"}]}`),
			ActualBody:   json.RawMessage(`{"items":[{"created_at":"` + wrong + `"}]}`),
		}}, DiffOptions{WriteTimestampWhitelist: []string{"http.GET /api/projects/{id}/ledger.created_at"}, InitialTimestamps: initial}).Diff
	}
	if diff(nil) != 0 {
		t.Fatal("a timestamp written during the replay must stay tolerated")
	}
	if diff(map[string]bool{old: true}) != 1 {
		t.Fatal("a wrong created_at on an existing row must be reported")
	}
}

func TestReadResponsesFixOnlyMatchingIDs(t *testing.T) {
	const a, b, c = "01M9G2DGE2PX5CJ7G8H2SWW0VD", "01M9G2DGJ295VF0P72TS21PN7P", "01M9G2DGE5AAAAAAAAAAAAAAAA"
	for _, method := range []string{"GET", "HEAD"} {
		t.Run(method, func(t *testing.T) {
			env := &Env{}
			call := func(method string, status int, expected, actual string) {
				t.Helper()
				d := P2HTTPDriver{handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Write([]byte(actual))
				})}
				raw, err := json.Marshal(HTTPEntry{Method: method, Path: "/api/test", Status: status, ResBody: json.RawMessage(expected)})
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := d.handleHTTP(t.Context(), env, TraceEntry{Raw: raw}); !ok || err != nil {
					t.Fatalf("handled=%v err=%v", ok, err)
				}
			}
			call(method, 200, `{"ids":["`+a+`","`+b+`"]}`, `{"ids":["`+a+`","`+c+`"]}`)
			if len(env.IDs.Reverse()) != 0 {
				t.Fatal("read paired distinct ids")
			}
			call("POST", 200, `{"id":"`+a+`"}`, `{"id":"`+b+`"}`)
			if len(env.IDs.Reverse()) != 0 {
				t.Fatal("POST remapped the existing id agreed on by a read")
			}
			call(method, 404, `{"id":"`+b+`"}`, `{"id":"`+b+`"}`)
			call("POST", 200, `{"id":"`+b+`"}`, `{"id":"`+c+`"}`)
			if env.IDs.Reverse()[c] != b {
				t.Fatal("a mismatched status or differing read ids blocked a new pair")
			}
		})
	}
}

func TestConcurrentHTTPWindowsRespectBothBoundsAndSkippedRequests(t *testing.T) {
	a := CapturedHTTP{Seq: 5, StartedMS: 100, TSMs: 500, Window: TimeWindow{Seq: 5}}
	b := CapturedHTTP{Seq: 4, StartedMS: 300, TSMs: 400, Window: TimeWindow{Seq: 4}}
	skipped := b
	skipped.Skipped = true
	for _, tc := range []struct {
		at      int64
		records []CapturedHTTP
		want    uint64
	}{
		{200, []CapturedHTTP{b, a}, 5},
		{350, []CapturedHTTP{b, a}, 4},
		{350, []CapturedHTTP{a, b}, 4},
		{350, []CapturedHTTP{skipped, a}, 5},
		{350, []CapturedHTTP{skipped}, 0},
		{450, []CapturedHTTP{b, a}, 5},
		{501, []CapturedHTTP{b, a}, 0},
		{100, []CapturedHTTP{b, a}, 5},
		{500, []CapturedHTTP{b, a}, 5},
	} {
		win, ok := attributedHTTPWindow(WSOutEntry{TraceSeq: 3, TSMs: tc.at}, tc.records)
		if ok != (tc.want != 0) || ok && win.Seq != tc.want {
			t.Errorf("at %d records=%v got %d,%v want %d", tc.at, tc.records, win.Seq, ok, tc.want)
		}
	}
}
