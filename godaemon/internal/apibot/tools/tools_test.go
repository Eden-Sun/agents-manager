package tools

import (
	"encoding/json"
	"testing"
)

func TestJSONUintAcceptsJSONNumberAndIntegralFloat(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want uint64
		ok   bool
	}{
		{"json number", json.Number("2"), 2, true},
		{"json number with fraction", json.Number("2.0"), 0, false},
		{"json number negative", json.Number("-1"), 0, false},
		{"float integral", float64(2), 2, true},
		{"float zero", float64(0), 0, true},
		{"float fraction", 1.5, 0, false},
		{"float negative", float64(-1), 0, false},
		{"float beyond exact range", float64(1 << 54), 0, false},
		{"string", "2", 0, false},
		{"missing", nil, 0, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			got, ok := jsonUint(c.v)
			if ok != c.ok || got != c.want {
				t.Fatalf("jsonUint(%v) = %d, %v; want %d, %v", c.v, got, ok, c.want, c.ok)
			}
		})
	}
}
