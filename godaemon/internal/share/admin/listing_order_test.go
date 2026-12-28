package admin

import "testing"

func TestRemoteOutboxTiesOrderByModifiedThenName(t *testing.T) {
	list, err := ParseOutboxList(outboxFrames("10 200 500\t00\ta.txt", "10 300 500\t00\tb.txt"), 0)
	if err != nil || len(list) != 2 || list[0].Name != "b.txt" || list[1].Name != "a.txt" {
		t.Fatalf("%+v %v", list, err)
	}
}
