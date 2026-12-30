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
