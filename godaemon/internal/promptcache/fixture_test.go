package promptcache

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func comparable(t *testing.T, raw string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err, raw)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case json.Number:
			if i, err := x.Int64(); err == nil {
				return i
			}
			f, _ := x.Float64()
			if f > -1e15 && f < 1e15 && f == float64(int64(f)) {
				return int64(f)
			}
			return f
		case map[string]any:
			for k, child := range x {
				x[k] = walk(child)
			}
		case []any:
			for i, child := range x {
				x[i] = walk(child)
			}
		}
		return v
	}
	return walk(v)
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestMatchesTheRustFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/rust.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Group string          `json:"group"`
		In    string          `json:"in"`
		Want  json.RawMessage `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for i, c := range cases {
		seen[c.Group]++
		var got string
		switch c.Group {
		case "token_count":
			got = "null"
			if u, total, ok := ParseTokenCountWithTotal(c.In); ok {
				var tv any
				if total != nil {
					tv = map[string]any{"input": total.Input, "cached": total.Cached, "output": total.Output}
				}
				got = marshal(t, map[string]any{"at_ms": u.AtMs, "input": u.Input, "cached": u.Cached, "window": u.Window, "total": tv})
			}
		case "statusline":
			got = marshal(t, FromStatusline(c.In))
		case "mask":
			masked, ok := MaskInvalidatedContext(c.In)
			var want *string
			if err := json.Unmarshal(c.Want, &want); err != nil {
				t.Fatal(err)
			}
			if ok != (want != nil) || (ok && masked != *want) {
				t.Errorf("case %d: masked=%v\n got %s\nwant %s", i, ok, masked, c.Want)
			}
			continue
		default:
			t.Fatal(c.Group)
		}
		if !reflect.DeepEqual(comparable(t, got), comparable(t, string(c.Want))) {
			t.Errorf("case %d %s %.200s:\n got %s\nwant %s", i, c.Group, c.In, got, c.Want)
		}
	}
	if seen["token_count"] < 20 || seen["statusline"] < 12 || seen["mask"] < 12 {
		t.Fatal(seen)
	}
}
