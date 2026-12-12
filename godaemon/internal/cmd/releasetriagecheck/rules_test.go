package releasetriagecheck

import (
	"reflect"
	"strings"
	"testing"
)

func TestAgyRulesAreConservativeAndTheIssueCandidatesAreFew(t *testing.T) {
	all := sourceSections("agy", fixture(t, "agy_1.4.4-1.4.6.md"))
	want := map[string][3]int{"1.4.6": {3, 8, 0}, "1.4.5": {2, 10, 0}, "1.4.4": {4, 14, 0}}
	kept, total := 0, 0
	for v, w := range want {
		k, u, d := bucketCounts(t, "agy", all, v)
		if [3]int{k, u, d} != w {
			t.Fatalf("agy %s = %v, want %v", v, [3]int{k, u, d}, w)
		}
		kept += k
		total += k + u + d
	}
	if kept != 9 || total != 41 {
		t.Fatalf("kept=%d total=%d, want 9 of 41", kept, total)
	}
	e := entriesOf(t, "agy", all, "1.4.6")
	perm := findPrefix(t, e, "Improved permission prompts")
	if perm.Bucket != BucketKept || !reflect.DeepEqual(perm.Categories, []string{"tui", "subagent"}) {
		t.Fatalf("permission: %+v", perm)
	}
	if findPrefix(t, e, "Improved terminal sandbox").Bucket != BucketUnmatched {
		t.Fatal("sandbox must be unmatched")
	}
}

func TestGrokRulesAreConservativeAndTheIssueCandidatesAreFew(t *testing.T) {
	all := sourceSections("grok", fixture(t, "grok_1.0.67.external.md"))
	want := map[string][3]int{"1.0.67": {2, 3, 0}, "1.0.66": {0, 3, 0}, "1.0.65": {2, 4, 0}, "1.0.64": {5, 14, 0}, "1.0.63": {3, 7, 0}}
	kept, total := 0, 0
	for v, w := range want {
		k, u, d := bucketCounts(t, "grok", all, v)
		if [3]int{k, u, d} != w {
			t.Fatalf("grok %s = %v, want %v", v, [3]int{k, u, d}, w)
		}
		kept += k
		total += k + u + d
	}
	if kept != 12 || total != 43 {
		t.Fatalf("kept=%d total=%d, want 12 of 43", kept, total)
	}
	e := entriesOf(t, "grok", all, "1.0.67")
	hooks := findPrefix(t, e, "**Quitting a session with hooks")
	if hooks.Bucket != BucketKept || !reflect.DeepEqual(hooks.Categories, []string{"hook"}) {
		t.Fatalf("hooks: %+v", hooks)
	}
}

func bucketCounts(t *testing.T, kind string, all []Section, version string) (int, int, int) {
	t.Helper()
	var k, u, d int
	for _, e := range entriesOf(t, kind, all, version) {
		switch e.Bucket {
		case BucketKept:
			k++
		case BucketUnmatched:
			u++
		case BucketDropped:
			d++
		}
	}
	return k, u, d
}

func findPrefix(t *testing.T, es []Entry, prefix string) Entry {
	t.Helper()
	for _, e := range es {
		if strings.HasPrefix(e.Text, prefix) {
			return e
		}
	}
	t.Fatalf("no entry starts with %q", prefix)
	return Entry{}
}
