package serdejson

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type canonicalFixture struct {
	Name     string `json:"name"`
	Input    string `json:"input"`
	Expected string `json:"expected"`
}

type invalidFixture struct {
	Name  string `json:"name"`
	Input string `json:"input"`
}

type serdeFixtureBundle struct {
	Canonical        []canonicalFixture `json:"canonical"`
	InvalidUnmarshal []invalidFixture   `json:"invalid_unmarshal"`
}

func loadFixtures(t *testing.T) serdeFixtureBundle {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "serde_fixtures.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var bundle serdeFixtureBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatalf("unmarshal fixtures: %v", err)
	}
	return bundle
}

func TestNormalizeAndMarshalMatchRustFixturesByteForByte(t *testing.T) {
	bundle := loadFixtures(t)
	if len(bundle.Canonical) == 0 {
		t.Fatal("no canonical fixtures loaded")
	}
	for _, tc := range bundle.Canonical {
		t.Run(tc.Name, func(t *testing.T) {
			gotNorm, err := Normalize([]byte(tc.Input))
			if err != nil {
				t.Fatalf("Normalize(%s): %v", tc.Input, err)
			}
			if string(gotNorm) != tc.Expected {
				t.Fatalf("Normalize mismatch\n got: %s\nwant: %s", string(gotNorm), tc.Expected)
			}

			gotRaw, err := MarshalString(json.RawMessage(tc.Input))
			if err != nil {
				t.Fatalf("Marshal(RawMessage): %v", err)
			}
			if gotRaw != tc.Expected {
				t.Fatalf("Marshal(RawMessage) mismatch\n got: %s\nwant: %s", gotRaw, tc.Expected)
			}
		})
	}
}

func TestUnmarshalRejectsTrailingGarbageAndInvalidJSON(t *testing.T) {
	bundle := loadFixtures(t)
	if len(bundle.InvalidUnmarshal) == 0 {
		t.Fatal("no invalid_unmarshal fixtures loaded")
	}
	for _, tc := range bundle.InvalidUnmarshal {
		t.Run(tc.Name, func(t *testing.T) {
			var v any
			if err := UnmarshalString(tc.Input, &v); err == nil {
				t.Fatalf("expected error for %q, got %#v", tc.Input, v)
			}
			var obj map[string]any
			if err := UnmarshalString(tc.Input, &obj); err == nil {
				t.Fatalf("expected typed error for %q, got %#v", tc.Input, obj)
			}
		})
	}
	var okVal map[string]any
	if err := UnmarshalString("  {\"a\":1} \n\t ", &okVal); err != nil {
		t.Fatalf("whitespace-padded JSON must succeed: %v", err)
	}
}

func TestMarshalStructSortsKeysAndNormalizesNestedValues(t *testing.T) {
	type embedded struct {
		B string `json:"b"`
	}
	type sample struct {
		Z     int             `json:"z"`
		A     float64         `json:"a"`
		Omit  string          `json:"omit,omitempty"`
		Skip  string          `json:"-"`
		Raw  json.RawMessage `json:"raw"`
		Text string          `json:"text"`
		embedded
	}
	v := sample{
		Z:        1,
		A:        1.0,
		Skip:     "ignored",
		Raw:      json.RawMessage(`{"z":1.50,"a":1e5}`),
		Text:     "x\u2028y\u2029z&<>",
		embedded: embedded{B: "ok"},
	}
	got, err := MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"a\":1.0,\"b\":\"ok\",\"raw\":{\"a\":100000.0,\"z\":1.5},\"text\":\"x\u2028y\u2029z&<>\",\"z\":1}"
	if got != want {
		t.Fatalf("struct marshal mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestMarshalSpecialFloatsAndLargeInts(t *testing.T) {
	type nums struct {
		Inf    float64 `json:"inf"`
		MaxI64 int64   `json:"max_i64"`
		MaxU64 uint64  `json:"max_u64"`
		MinI64 int64   `json:"min_i64"`
		NaN    float64 `json:"nan"`
		NegInf float64 `json:"neg_inf"`
		NegZ   float64 `json:"neg_z"`
	}
	got, err := MarshalString(nums{
		Inf:    math.Inf(1),
		MaxI64: math.MaxInt64,
		MaxU64: math.MaxUint64,
		MinI64: math.MinInt64,
		NaN:    math.NaN(),
		NegInf: math.Inf(-1),
		NegZ:   math.Copysign(0, -1),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"inf":null,"max_i64":9223372036854775807,"max_u64":18446744073709551615,"min_i64":-9223372036854775808,"nan":null,"neg_inf":null,"neg_z":-0.0}`
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}
