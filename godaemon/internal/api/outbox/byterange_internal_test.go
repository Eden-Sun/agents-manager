package outbox

import "testing"

func TestParseByteRange(t *testing.T) {
	cases := []struct {
		header        string
		size          int64
		start, length int64
		kind          rangeKind
	}{
		{"", 10, 0, 0, rangeNone},
		{"bytes=0-", 10, 0, 10, rangeOK},
		{"bytes=0-0", 10, 0, 1, rangeOK},
		{"bytes=2-5", 10, 2, 4, rangeOK},
		{"bytes=2-99", 10, 2, 8, rangeOK},
		{"bytes=9-", 10, 9, 1, rangeOK},
		{"bytes=-3", 10, 7, 3, rangeOK},
		{"bytes=-99", 10, 0, 10, rangeOK},
		{"bytes=10-", 10, 0, 0, rangeUnsatisfiable},
		{"bytes=50-60", 10, 0, 0, rangeUnsatisfiable},
		{"bytes=-0", 10, 0, 0, rangeUnsatisfiable},
		{"bytes=0-", 0, 0, 0, rangeUnsatisfiable},
		{"bytes=-5", 0, 0, 0, rangeUnsatisfiable},
		{"bytes=0-1,4-5", 10, 0, 0, rangeNone},
		{"bytes=5-2", 10, 0, 0, rangeNone},
		{"bytes=-", 10, 0, 0, rangeNone},
		{"bytes=a-b", 10, 0, 0, rangeNone},
		{"bytes=1", 10, 0, 0, rangeNone},
		{"bytes=+1-2", 10, 0, 0, rangeNone},
		{"bytes=-1-2", 10, 0, 0, rangeNone},
		{"bytes=1 - 2", 10, 0, 0, rangeNone},
		{"items=0-1", 10, 0, 0, rangeNone},
		{"bytes=99999999999999999999-", 10, 0, 0, rangeNone},
		{"bytes=0-99999999999999999999", 10, 0, 0, rangeNone},
		{"bytes=-99999999999999999999", 10, 0, 0, rangeNone},
	}
	for _, c := range cases {
		start, length, kind := parseByteRange(c.header, c.size)
		if start != c.start || length != c.length || kind != c.kind {
			t.Errorf("%q size %d = (%d, %d, %d), want (%d, %d, %d)", c.header, c.size, start, length, kind, c.start, c.length, c.kind)
		}
		if kind == rangeOK && (start < 0 || length < 1 || start+length > c.size) {
			t.Errorf("%q size %d: slice %d+%d leaves the file", c.header, c.size, start, length)
		}
	}
}
