package shellstream

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func u32(v uint32) *uint32 { return &v }

func TestCadenceStartsFastBacksOffToOneSecondAndSnapsBackOnChange(t *testing.T) {
	var c Cadence
	if c.Delay() != 50*time.Millisecond {
		t.Fatalf("start %v", c.Delay())
	}
	var seen []int64
	for range 6 {
		c.Observe(false)
		seen = append(seen, c.Delay().Milliseconds())
	}
	if want := []int64{100, 200, 400, 800, 1000, 1000}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("沒變化就逐步加倍，封頂 1s: %v", seen)
	}
	c.Observe(true)
	if c.Delay() != 50*time.Millisecond {
		t.Fatal("有變化立刻回到 50ms")
	}
	c.Observe(false)
	c.Reset()
	if c.Delay() != 50*time.Millisecond {
		t.Fatal("被喚醒也回到最快")
	}
	for range 40 {
		c.Observe(false)
	}
	if c.idleSteps != 8 || c.Delay() != time.Second {
		t.Fatalf("閒置步數封頂 8、間隔封頂 1s: %d %v", c.idleSteps, c.Delay())
	}
}

func TestFingerprintMovesWithTextAndGeometryOnly(t *testing.T) {
	a := Fingerprint("$ ls", u32(80), u32(24))
	if a != Fingerprint("$ ls", u32(80), u32(24)) {
		t.Fatal("同內容同指紋")
	}
	for name, other := range map[string]uint64{
		"文字變了要變":      Fingerprint("$ ls\n", u32(80), u32(24)),
		"寬度變了也要變":     Fingerprint("$ ls", u32(120), u32(24)),
		"高度變了也要變":     Fingerprint("$ ls", u32(80), u32(25)),
		"幾何未知與已知要分得開": Fingerprint("$ ls", nil, nil),
		"寬高對調要分得開":    Fingerprint("$ ls", u32(24), u32(80)),
		"只缺高度要分得開":    Fingerprint("$ ls", u32(80), nil),
	} {
		if other == a {
			t.Error(name)
		}
	}
}

func TestWireShapesMatchTheDocumentedContractByteForByte(t *testing.T) {
	snap := &Frame{Seq: 3, Body: Snapshot{Text: "\x1b[0mhi", Cols: u32(80)}}
	if got, want := string(snap.Message()), `{"cols":80,"rows":null,"seq":3,"text":"\u001b[0mhi","type":"frame"}`; got != want {
		t.Fatalf("snapshot\n got %s\nwant %s", got, want)
	}
	raw := &Frame{Seq: 4, Body: Raw{Cols: 100, Rows: 30, Bytes: []byte("hi")}}
	if got, want := string(raw.Message()), `{"cols":100,"data":"aGk=","full":false,"rows":30,"seq":4,"type":"raw"}`; got != want {
		t.Fatalf("raw\n got %s\nwant %s", got, want)
	}
	empty := &Frame{Seq: 5, Body: Raw{Full: true, Cols: 1, Rows: 1}}
	if got, want := string(empty.Message()), `{"cols":1,"data":"","full":true,"rows":1,"seq":5,"type":"raw"}`; got != want {
		t.Fatalf("empty raw\n got %s\nwant %s", got, want)
	}
	if got, want := string(ErrorMessage("not_found")), `{"code":"not_found","type":"error"}`; got != want {
		t.Fatalf("error\n got %s\nwant %s", got, want)
	}
}

func TestSizeMessagesAreCheckedAndOutOfRangeOnesAreIgnored(t *testing.T) {
	ok := map[string][2]uint32{
		`{"type":"size","cols":120,"rows":40}`:                   {120, 40},
		` { "rows" : 1 , "type" : "size" , "cols" : 500 } `:      {500, 1},
		`{"type":"size","cols":7,"rows":9,"cols":120,"x":[1,2]}`: {120, 9},
		`{"type":"size","cols":80,"rows":24,"extra":1e308}`:      {80, 24},
	}
	for in, want := range ok {
		c, r, good := ParseSize(in)
		if !good || c != want[0] || r != want[1] {
			t.Errorf("%s: got %d %d %v", in, c, r, good)
		}
	}
	for _, in := range []string{
		`{"type":"size","cols":80,"rows":24,"extra":1e999}`,
		`{"type":"size","cols":80,"rows":24,"extra":-1e999}`,
		`{"type":"size","cols":80,"rows":24,"extra":[{"n":1e400}]}`,
		`{"type":"size","cols":0,"rows":40}`,
		`{"type":"size","cols":501,"rows":40}`,
		`{"type":"size","cols":"80","rows":24}`,
		`{"type":"size","cols":80.0,"rows":24}`,
		`{"type":"size","cols":8e1,"rows":24}`,
		`{"type":"size","cols":-1,"rows":24}`,
		`{"type":"size","cols":4294967376,"rows":24}`,
		`{"type":"size","cols":80}`,
		`{"type":"SIZE","cols":80,"rows":24}`,
		`{"type":null,"cols":80,"rows":24}`,
		`{"type":"size","cols":80,"rows":24} x`,
		`[{"type":"size","cols":80,"rows":24}]`,
		`{"type":"raw"}`,
		"not json",
	} {
		if _, _, good := ParseSize(in); good {
			t.Errorf("%s 應該當沒送", in)
		}
	}
}

func TestErrorsMapToCodesWithoutLeakingMessages(t *testing.T) {
	cases := map[string]error{
		"not_found":   &ports.LcError{Kind: ports.LcNotFound, Message: "shell"},
		"upstream":    &ports.LcError{Kind: ports.LcUpstream, Message: "herdr socket /run/secret"},
		"bad_request": &ports.LcError{Kind: ports.LcBad, Message: "bad source"},
		"error":       errors.New("boom /run/secret"),
	}
	for want, err := range cases {
		if got := ErrorCode(err); got != want {
			t.Errorf("%v: got %s want %s", err, got, want)
		}
	}
	for kind, want := range map[ports.LcErrorKind]string{
		ports.LcNotFoundValue: "not_found", ports.LcBadValue: "bad_request", ports.LcConflict: "error", ports.LcUnavailable: "error",
	} {
		if got := ErrorCode(&ports.LcError{Kind: kind}); got != want {
			t.Errorf("%s: got %s want %s", kind, got, want)
		}
	}
}
