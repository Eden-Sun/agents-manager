package calltalk

import (
	"testing"
	"time"
)

func TestDeliveryMarksJoinClaudeLinesInOrder(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(n int) string { return stamp(base.Add(time.Duration(n) * time.Second)) }
	r := &Record{Lines: []Line{
		{ID: "1", At: at(1), Who: WhoClaude, Text: "好 的"},
		{ID: "2", At: at(2), Who: WhoUser, Text: "好的"},
		{ID: "3", At: at(10), Who: WhoClaude, Text: "好的"},
	}}
	marks := map[uint64]delivery{
		1: {text: "好的", at: base.Add(2 * time.Second), state: "dropped", reason: "off"},
		2: {text: "好的", at: base.Add(3 * time.Second), state: "partly", reason: "called"},
		3: {text: "沒有這句", at: base, state: "dropped"},
	}
	if !r.markDeliveries(marks) {
		t.Fatal("unchanged")
	}
	if r.Lines[0].Delivery != "dropped" || r.Lines[1].Delivery != "" || r.Lines[2].Delivery != "partly" {
		t.Fatalf("%+v", r.Lines)
	}
	if r.markDeliveries(marks) {
		t.Fatal("changed again")
	}
	late := &Record{}
	late.markDeliveries(marks)
	late.Lines = []Line{{ID: "9", At: at(200), Who: WhoClaude, Text: "好的"}}
	late.markDeliveries(marks)
	if late.Lines[0].Delivery != "" {
		t.Fatal("a far line took a mark")
	}
}

func TestTheRepeatCueIsRecordedAsOurs(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &Record{Lines: []Line{
		{ID: "1", At: stamp(base.Add(time.Second)), Who: WhoUser, Text: "请把你刚才的回答再说一次", Speaker: "x"},
		{ID: "2", At: stamp(base.Add(2 * time.Second)), Who: WhoUser, Text: "請把你剛才的回答再說一次。"},
	}}
	if !r.markRepeats([]span{{from: base, to: base.Add(2 * time.Second)}}) || r.Lines[0].Who != WhoAGM || r.Lines[0].Speaker != "" || r.Lines[1].Who != WhoUser {
		t.Fatalf("%+v", r.Lines)
	}
}

func TestAGrownLineStillTakesItsMark(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	line := func(id string, n int, text string) Line {
		return Line{ID: id, At: stamp(base.Add(time.Duration(n) * time.Second)), Who: WhoClaude, Text: text}
	}
	mark := func(n int, text string) delivery {
		return delivery{text: text, at: base.Add(time.Duration(n) * time.Second), state: "dropped"}
	}
	grown := &Record{Lines: []Line{line("1", 1, "今天先把進度說完，然後再看下一步")}}
	grown.markDeliveries(map[uint64]delivery{1: mark(1, "今天先把進度說完")})
	if grown.Lines[0].Delivery == "" {
		t.Fatal("grown line")
	}
	two := &Record{Lines: []Line{line("1", 1, "今天先把進度說完，然後"), line("2", 5, "今天先把進度說完")}}
	two.markDeliveries(map[uint64]delivery{1: mark(1, "今天先把進度說完")})
	if two.Lines[0].Delivery != "" || two.Lines[1].Delivery == "" {
		t.Fatalf("equal wins: %+v", two.Lines)
	}
	two.markDeliveries(map[uint64]delivery{1: mark(1, "今天先把進度說完"), 2: mark(5, "今天先把進度說完")})
	if two.Lines[0].Delivery == "" || two.Lines[1].Delivery == "" {
		t.Fatalf("one each: %+v", two.Lines)
	}
	short := &Record{Lines: []Line{line("1", 1, "今天先這樣，明天再說")}}
	short.markDeliveries(map[uint64]delivery{1: mark(1, "今天先這樣")})
	if short.Lines[0].Delivery != "" {
		t.Fatal("a short text matched by its beginning")
	}
}

func TestAnUnchangedReadDoesNotMarkAgain(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	line := Line{ID: "1", At: stamp(base.Add(time.Second)), Who: WhoClaude, Text: "好的"}
	s := &session{rec: Record{StartedAt: stamp(base)}, marks: map[uint64]delivery{1: {text: "好的", at: base, state: "dropped"}}}
	s.apply([]Line{line}, 0)
	if s.rec.Lines[0].Delivery != "dropped" {
		t.Fatalf("%+v", s.rec.Lines)
	}
	s.rec.Lines[0].Delivery = "untouched"
	s.apply([]Line{line}, 0)
	if s.rec.Lines[0].Delivery != "untouched" {
		t.Fatal("marked again without a change")
	}
}

func TestDeliveredOnlyStoresTheMark(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &session{rec: Record{StartedAt: stamp(base), Lines: []Line{{ID: "1", At: stamp(base), Who: WhoClaude, Text: "好的"}}}}
	r := &Recorder{calls: map[string]*session{"c": s}}
	s.mu.Lock()
	r.Delivered("c", 1, "好的", base, "dropped", "off")
	s.mu.Unlock()
	if s.rec.Lines[0].Delivery != "" || !s.dirty {
		t.Fatalf("%+v", s.rec.Lines[0])
	}
	s.apply(nil, 0)
	if s.rec.Lines[0].Delivery != "dropped" || !s.unsaved || s.dirty {
		t.Fatalf("%+v", s.rec.Lines[0])
	}
}
