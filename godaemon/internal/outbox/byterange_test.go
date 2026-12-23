package outbox

import "testing"

func TestParseByteRange(t *testing.T) {
	cases := []struct {
		header        string
		size          int64
		start, length int64
		kind          RangeKind
	}{
		{"", 10, 0, 0, RangeNone},
		{"bytes=0-", 10, 0, 10, RangeOK},
		{"bytes=0-0", 10, 0, 1, RangeOK},
		{"bytes=2-5", 10, 2, 4, RangeOK},
		{"bytes=2-99", 10, 2, 8, RangeOK},
		{"bytes=9-", 10, 9, 1, RangeOK},
		{"bytes=-3", 10, 7, 3, RangeOK},
		{"bytes=-99", 10, 0, 10, RangeOK},
		{"bytes=10-", 10, 0, 0, RangeUnsatisfiable},
		{"bytes=50-60", 10, 0, 0, RangeUnsatisfiable},
		{"bytes=-0", 10, 0, 0, RangeUnsatisfiable},
		{"bytes=0-", 0, 0, 0, RangeUnsatisfiable},
		{"bytes=-5", 0, 0, 0, RangeUnsatisfiable},
		{"bytes=0-1,4-5", 10, 0, 0, RangeNone},
		{"bytes=5-2", 10, 0, 0, RangeNone},
		{"bytes=-", 10, 0, 0, RangeNone},
		{"bytes=a-b", 10, 0, 0, RangeNone},
		{"bytes=1", 10, 0, 0, RangeNone},
		{"bytes=+1-2", 10, 0, 0, RangeNone},
		{"bytes=-1-2", 10, 0, 0, RangeNone},
		{"bytes=1 - 2", 10, 0, 0, RangeNone},
		{"items=0-1", 10, 0, 0, RangeNone},
		{"bytes=99999999999999999999-", 10, 0, 0, RangeNone},
		{"bytes=0-99999999999999999999", 10, 0, 0, RangeNone},
		{"bytes=-99999999999999999999", 10, 0, 0, RangeNone},
	}
	for _, c := range cases {
		start, length, kind := ParseByteRange(c.header, c.size)
		if start != c.start || length != c.length || kind != c.kind {
			t.Errorf("%q size %d = (%d, %d, %d), want (%d, %d, %d)", c.header, c.size, start, length, kind, c.start, c.length, c.kind)
		}
		if kind == RangeOK && (start < 0 || length < 1 || start+length > c.size) {
			t.Errorf("%q size %d: slice %d+%d leaves the file", c.header, c.size, start, length)
		}
	}
}
