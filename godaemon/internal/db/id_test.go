package db

import (
	"regexp"
	"testing"
)

func TestULIDShapeOrderAndTimestamp(t *testing.T) {
	t.Parallel()
	if got := encodeULID(1469918176385, [10]byte{}); got != "01ARYZ6S410000000000000000" {
		t.Fatalf("encode = %s", got)
	}
	shape := regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	prev := ""
	for i := 0; i < 2000; i++ {
		id := NewULID()
		if !shape.MatchString(id) || id <= prev {
			t.Fatalf("id %q after %q", id, prev)
		}
		prev = id
	}
	if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`).MatchString(Now()) {
		t.Fatalf("now = %s", Now())
	}
}
