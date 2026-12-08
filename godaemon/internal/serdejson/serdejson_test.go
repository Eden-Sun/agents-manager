package serdejson

import (
	"bytes"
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

type f32Fixture struct {
	Bits     uint32 `json:"bits"`
	Expected string `json:"expected"`
}

type structMarshalFixture struct {
	Ordered       string `json:"ordered"`
	Sorted        string `json:"sorted"`
	PrettyOrdered string `json:"pretty_ordered"`
	PrettySorted  string `json:"pretty_sorted"`
}

type invalidFixture struct {
	Name  string `json:"name"`
	Input string `json:"input"`
}

type structFixtureInner struct {
	Count int64  `json:"count" serde:"default"`
	Label string `json:"label" serde:"default"`
}

type structFixtureCfg struct {
	KeepWarm bool                 `json:"keep_warm" serde:"default"`
	Name     string               `json:"name" serde:"default"`
	Inner    structFixtureInner   `json:"inner" serde:"default"`
	Items    []structFixtureInner `json:"items" serde:"default"`
	RawBytes []byte               `json:"raw_bytes" serde:"default"`
}

type structUnmarshalFixture struct {
	Name       string            `json:"name"`
	Input      string            `json:"input"`
	AllowOK    bool              `json:"allow_ok"`
	AllowValue *structFixtureCfg `json:"allow_value"`
	DenyOK     bool              `json:"deny_ok"`
	DenyValue  *structFixtureCfg `json:"deny_value"`
}

type strictTypedFixture struct {
	Name  string `json:"name"`
	Input string `json:"input"`
	OK    bool   `json:"ok"`
}

type serdeFixtureBundle struct {
	Canonical        []canonicalFixture       `json:"canonical"`
	F32Format        []f32Fixture             `json:"f32_format"`
	StructMarshal    structMarshalFixture     `json:"struct_marshal"`
	InvalidUnmarshal []invalidFixture         `json:"invalid_unmarshal"`
	StructUnmarshal  []structUnmarshalFixture `json:"struct_unmarshal"`
	StrictTyped      []strictTypedFixture     `json:"strict_typed"`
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

func TestF32FormatMatchesRustFixtures(t *testing.T) {
	bundle := loadFixtures(t)
	if len(bundle.F32Format) == 0 {
		t.Fatal("no f32 fixtures loaded")
	}
	for _, tc := range bundle.F32Format {
		f := math.Float32frombits(tc.Bits)
		got, err := MarshalString(f)
		if err != nil {
			t.Fatalf("bits=%08x: %v", tc.Bits, err)
		}
		if got != tc.Expected {
			t.Fatalf("f32 bits=%08x (%g): got %s want %s", tc.Bits, f, got, tc.Expected)
		}
	}
}

func TestStructMarshalDeclarationOrderVsSorted(t *testing.T) {
	bundle := loadFixtures(t)
	type orderedSample struct {
		ZFirst     int64              `json:"z_first"`
		ABytes     []byte             `json:"a_bytes"`
		MF32       float32            `json:"m_f32"`
		BF64       float64            `json:"b_f64"`
		CText      string             `json:"c_text"`
		OptNone    *string            `json:"opt_none,omitempty"`
		OptSome    *string            `json:"opt_some,omitempty"`
		EmptyBytes []byte             `json:"empty_bytes"`
		Nested     structFixtureInner `json:"nested"`
	}
	present := "present"
	sample := orderedSample{
		ZFirst:     7,
		ABytes:     []byte{0, 1, 2, 255},
		MF32:       1e12,
		BF64:       1.0,
		CText:      "x\u2028y\u2029z&<>",
		OptNone:    nil,
		OptSome:    &present,
		EmptyBytes: []byte{},
		Nested:     structFixtureInner{Count: 3, Label: "hi"},
	}

	gotOrdered, err := MarshalString(sample)
	if err != nil {
		t.Fatal(err)
	}
	if gotOrdered != bundle.StructMarshal.Ordered {
		t.Fatalf("ordered mismatch\n got: %s\nwant: %s", gotOrdered, bundle.StructMarshal.Ordered)
	}

	gotSorted, err := MarshalSortedString(sample)
	if err != nil {
		t.Fatal(err)
	}
	if gotSorted != bundle.StructMarshal.Sorted {
		t.Fatalf("sorted mismatch\n got: %s\nwant: %s", gotSorted, bundle.StructMarshal.Sorted)
	}

	gotPretty, err := MarshalPrettyString(sample)
	if err != nil {
		t.Fatal(err)
	}
	if gotPretty != bundle.StructMarshal.PrettyOrdered {
		t.Fatalf("pretty ordered mismatch\n got:\n%s\nwant:\n%s", gotPretty, bundle.StructMarshal.PrettyOrdered)
	}

	gotPrettySorted, err := MarshalPrettySortedString(sample)
	if err != nil {
		t.Fatal(err)
	}
	if gotPrettySorted != bundle.StructMarshal.PrettySorted {
		t.Fatalf("pretty sorted mismatch\n got:\n%s\nwant:\n%s", gotPrettySorted, bundle.StructMarshal.PrettySorted)
	}
}

func TestUnmarshalRejectsTrailingGarbageSurrogatesAndDeepNesting(t *testing.T) {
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

func equalStructCfg(a, b structFixtureCfg) bool {
	if a.KeepWarm != b.KeepWarm || a.Name != b.Name || a.Inner != b.Inner {
		return false
	}
	if !bytes.Equal(a.RawBytes, b.RawBytes) {
		return false
	}
	if len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if a.Items[i] != b.Items[i] {
			return false
		}
	}
	return true
}

func TestStructUnmarshalMatchesRustFixtures(t *testing.T) {
	bundle := loadFixtures(t)
	if len(bundle.StructUnmarshal) == 0 {
		t.Fatal("no struct_unmarshal fixtures loaded")
	}
	for _, tc := range bundle.StructUnmarshal {
		t.Run(tc.Name, func(t *testing.T) {
			var gotAllow structFixtureCfg
			errAllow := UnmarshalString(tc.Input, &gotAllow)
			if tc.AllowOK {
				if errAllow != nil {
					t.Fatalf("allow mode unexpected error: %v", errAllow)
				}
				if tc.AllowValue != nil && !equalStructCfg(gotAllow, *tc.AllowValue) {
					t.Fatalf("allow mode mismatch\n got: %+v\nwant: %+v", gotAllow, *tc.AllowValue)
				}
			} else if errAllow == nil {
				t.Fatalf("allow mode expected error, got %+v", gotAllow)
			}

			var gotDeny structFixtureCfg
			errDeny := UnmarshalStringWithOptions(tc.Input, &gotDeny, UnmarshalOptions{DenyUnknownFields: true})
			if tc.DenyOK {
				if errDeny != nil {
					t.Fatalf("deny mode unexpected error: %v", errDeny)
				}
				if tc.DenyValue != nil && !equalStructCfg(gotDeny, *tc.DenyValue) {
					t.Fatalf("deny mode mismatch\n got: %+v\nwant: %+v", gotDeny, *tc.DenyValue)
				}
			} else if errDeny == nil {
				t.Fatalf("deny mode expected error, got %+v", gotDeny)
			}
		})
	}
}

func TestMarshalSpecialFloatsLargeIntsAndBytes(t *testing.T) {
	type nums struct {
		Inf      float64 `json:"inf"`
		MaxI64   int64   `json:"max_i64"`
		MaxU64   uint64  `json:"max_u64"`
		MinI64   int64   `json:"min_i64"`
		NaN      float64 `json:"nan"`
		NegInf   float64 `json:"neg_inf"`
		NegZ     float64 `json:"neg_z"`
		Bytes    []byte  `json:"bytes"`
		NilBytes []byte  `json:"nil_bytes"`
	}
	got, err := MarshalString(nums{
		Inf:      math.Inf(1),
		MaxI64:   math.MaxInt64,
		MaxU64:   math.MaxUint64,
		MinI64:   math.MinInt64,
		NaN:      math.NaN(),
		NegInf:   math.Inf(-1),
		NegZ:     math.Copysign(0, -1),
		Bytes:    []byte{1, 2},
		NilBytes: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"inf":null,"max_i64":9223372036854775807,"max_u64":18446744073709551615,"min_i64":-9223372036854775808,"nan":null,"neg_inf":null,"neg_z":-0.0,"bytes":[1,2],"nil_bytes":null}`
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestStructUnmarshalMapValueEnforcesCaseAndDuplicates(t *testing.T) {
	var m map[string]structFixtureInner
	if err := UnmarshalString(`{"k":{"COUNT":9,"label":"ok"}}`, &m); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m["k"].Count != 0 || m["k"].Label != "ok" {
		t.Fatalf("case-mismatched key must be ignored: %+v", m["k"])
	}
	if err := UnmarshalStringWithOptions(`{"k":{"COUNT":9}}`, &m, UnmarshalOptions{DenyUnknownFields: true}); err == nil {
		t.Fatal("expected unknown field error in map value struct")
	}
	if err := UnmarshalString(`{"k":{"count":1,"count":2}}`, &m); err == nil {
		t.Fatal("expected duplicate field error in map value struct")
	}
}

func TestStrictTypedUnmarshalMatchesRustFixtures(t *testing.T) {
	bundle := loadFixtures(t)
	if len(bundle.StrictTyped) == 0 {
		t.Fatal("no strict_typed fixtures loaded")
	}
	type strictModel struct {
		N     int64              `json:"n"`
		S     string             `json:"s"`
		B     bool               `json:"b"`
		Inner structFixtureInner `json:"inner"`
		Pair  [2]int64           `json:"pair"`
		List  []int64            `json:"list"`
		DefN  int64              `json:"def_n" serde:"default"`
		OptN  *int64             `json:"opt_n"`
	}
	for _, tc := range bundle.StrictTyped {
		t.Run(tc.Name, func(t *testing.T) {
			var got strictModel
			err := UnmarshalString(tc.Input, &got)
			if tc.OK && err != nil {
				t.Fatalf("expected ok, got error: %v", err)
			}
			if !tc.OK && err == nil {
				t.Fatalf("expected error, got %+v", got)
			}
		})
	}

	var defTarget strictModel
	if err := UnmarshalStringWithOptions(`{"n":1}`, &defTarget, UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		t.Fatalf("DefaultMissingFields must allow missing non-pointer fields: %v", err)
	}
	if err := Unmarshal([]byte{'"', 0xff, '"'}, new(any)); err == nil {
		t.Fatal("invalid UTF-8 bytes must be rejected")
	}
}
