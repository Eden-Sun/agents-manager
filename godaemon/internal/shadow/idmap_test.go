package shadow

import (
	"encoding/json"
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
	if !learnsIDs(200, 200, body) {
		t.Fatal("same status with a recorded body must teach ids")
	}
	if learnsIDs(200, 404, body) || learnsIDs(404, 200, body) {
		t.Fatal("a status mismatch must not teach ids")
	}
	if learnsIDs(200, 200, json.RawMessage(`{"omitted":true,"reason":"stream"}`)) {
		t.Fatal("an omitted body must not teach ids")
	}
}
