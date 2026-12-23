package outbox

import (
	"strconv"
	"strings"
)

type RangeKind int

const (
	RangeNone RangeKind = iota
	RangeOK
	RangeUnsatisfiable
)

type RangeSpec struct {
	First int64
	Last  int64
}

func ParseRangeSpec(header string) (RangeSpec, bool) {
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return RangeSpec{}, false
	}
	first, last, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok || !allDigits(first) || !allDigits(last) || (first == "" && last == "") {
		return RangeSpec{}, false
	}
	out := RangeSpec{First: -1, Last: -1}
	var err error
	if first != "" {
		if out.First, err = strconv.ParseInt(first, 10, 64); err != nil {
			return RangeSpec{}, false
		}
	}
	if last != "" {
		if out.Last, err = strconv.ParseInt(last, 10, 64); err != nil {
			return RangeSpec{}, false
		}
	}
	if out.First >= 0 && out.Last >= 0 && out.Last < out.First {
		return RangeSpec{}, false
	}
	return out, true
}

func (s RangeSpec) Resolve(size int64) (start, length int64, kind RangeKind) {
	if s.First < 0 {
		if s.Last == 0 || size == 0 {
			return 0, 0, RangeUnsatisfiable
		}
		n := min(s.Last, size)
		return size - n, n, RangeOK
	}
	if s.First >= size {
		return 0, 0, RangeUnsatisfiable
	}
	end := size - 1
	if s.Last >= 0 && s.Last < end {
		end = s.Last
	}
	return s.First, end - s.First + 1, RangeOK
}

func ParseByteRange(header string, size int64) (start, length int64, kind RangeKind) {
	spec, ok := ParseRangeSpec(header)
	if !ok {
		return 0, 0, RangeNone
	}
	return spec.Resolve(size)
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
