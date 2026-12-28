package outbox

import (
	"slices"
	"unicode/utf16"
)

func CodeUnitLess(a, b string) bool {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) < 0
}

func ListOrderLess(aLanded, aModified, bLanded, bModified int64, aName, bName string) bool {
	if aLanded != bLanded {
		return aLanded > bLanded
	}
	if aModified != bModified {
		return aModified > bModified
	}
	return CodeUnitLess(aName, bName)
}
