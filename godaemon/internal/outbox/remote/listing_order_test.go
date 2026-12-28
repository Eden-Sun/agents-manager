package remote

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRemoteListTiesOrderByModifiedThenName(t *testing.T) {
	out := "AM_OUTBOX_OK\n1 100 500\t68690a\ta.pdf\n1 200 500\t68690a\tb.pdf\nAM_OUTBOX_DONE\n"
	files, ok := ParseList(out, 0)
	if !ok || len(files) != 2 || files[0].Name != "b.pdf" || files[1].Name != "a.pdf" {
		t.Fatalf("%+v", files)
	}
}

func TestRemoteListReadsNanosecondsWhenHelperSendsThem(t *testing.T) {
	out := "AM_OUTBOX_OK\n1 100 500 100.000000001 500.000000002\t68690a\ta.pdf\n1 200 500\t68690a\tb.pdf\nAM_OUTBOX_DONE\n"
	files, ok := ParseList(out, 0)
	if !ok || len(files) != 2 {
		t.Fatalf("%+v", files)
	}
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"version_ns":"500000000002"`) || !strings.Contains(s, `"version":"1-100000000001-500000000002"`) {
		t.Fatalf("%s", s)
	}
	if strings.Count(s, "version_ns") != 1 || strings.Count(s, `"version"`) != 1 {
		t.Fatalf("old-format entry carried a version: %s", s)
	}
}
