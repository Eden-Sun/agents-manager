package schedules

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
)

func TestSpecJSONMatchesRustBytesForEveryMode(t *testing.T) {
	raw, err := os.ReadFile("testdata/spec_json_rust.tsv")
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]bool{}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	for _, line := range lines {
		in, want, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("bad golden line: %q", line)
		}
		var spec schedcore.Spec
		if err := json.Unmarshal([]byte(in), &spec); err != nil {
			t.Fatalf("decode %s: %v", in, err)
		}
		modes[spec.Mode] = true
		got, err := encodeSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("spec_json drift for %s\n got %s\nwant %s", in, got, want)
		}
	}
	for _, m := range []string{"once", "interval", "daily", "weekly"} {
		if !modes[m] {
			t.Fatalf("golden has no %s case", m)
		}
	}
}

func TestSpecJSONIsNotSortedAndKeepsWeekdaysArray(t *testing.T) {
	got, err := encodeSpec(schedcore.Spec{Mode: "weekly", Time: "09:00"})
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"mode":"weekly","time":"09:00","weekdays":[],"slots":[]}` {
		t.Fatalf("empty weekly = %s", got)
	}
}

func TestIntervalAnchorUsesChronoFixedDigits(t *testing.T) {
	cases := map[string]string{
		"2026-10-17T12:00:00.120Z":       "2026-10-17T12:00:00.120Z",
		"2026-10-17T12:00:00.123456789Z": "2026-10-17T12:00:00.123456789Z",
		"2026-10-17T12:00:00.000000001Z": "2026-10-17T12:00:00.000000001Z",
	}
	for in, want := range cases {
		var spec schedcore.Spec
		if err := json.Unmarshal([]byte(`{"mode":"interval","every_secs":60,"anchor":"`+in+`"}`), &spec); err != nil {
			t.Fatal(err)
		}
		got, err := encodeSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, `"anchor":"`+want+`"`) {
			t.Fatalf("anchor %s -> %s", in, got)
		}
	}
}
