package releasetriagecheck

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

const fixtureDir = "../../../../crates/am-base/src/release_triage/fixtures/"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func claudeSections(t *testing.T) []Section {
	t.Helper()
	return sourceSections("claude", fixture(t, "claude_2.1.276-278.md"))
}

func entriesOf(t *testing.T, kind string, all []Section, version string) []Entry {
	t.Helper()
	for _, s := range all {
		if s.Version == version {
			es, err := buildEntries(kind, s)
			if err != nil {
				t.Fatal(err)
			}
			return es
		}
	}
	t.Fatalf("no section %s", version)
	return nil
}

func findEntry(t *testing.T, es []Entry, needle string) Entry {
	t.Helper()
	var hit []Entry
	for _, e := range es {
		if strings.Contains(e.Text, needle) {
			hit = append(hit, e)
		}
	}
	if len(hit) != 1 {
		t.Fatalf("「%s」應該剛好命中一條，實際 %d", needle, len(hit))
	}
	return hit[0]
}

type fakeLedger struct {
	rows   map[string]*Row
	closed bool
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{rows: map[string]*Row{}}
}

func rowKey(kind, version string) string {
	return kind + "\x00" + version
}

func (f *fakeLedger) kindRows(kind string) []*Row {
	var out []*Row
	for _, r := range f.rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeLedger) MaxVersion(kind string) (string, bool, error) {
	best, bestV, found := "", ver{}, false
	for _, r := range f.kindRows(kind) {
		v := parseVer(r.Version)
		if !v.ok {
			continue
		}
		if !found || cmpVer(v, bestV) > 0 || (cmpVer(v, bestV) == 0 && r.Version > best) {
			best, bestV, found = r.Version, v, true
		}
	}
	return best, found, nil
}

func (f *fakeLedger) InsertBaseline(kind, version string) error {
	if _, ok := f.rows[rowKey(kind, version)]; !ok {
		f.rows[rowKey(kind, version)] = &Row{Kind: kind, Version: version, Status: StatusEmpty, Entries: []Entry{}}
	}
	return nil
}

func (f *fakeLedger) InsertVersion(kind, version string, entries []Entry) error {
	if _, ok := f.rows[rowKey(kind, version)]; ok {
		return nil
	}
	status := StatusEmpty
	for _, e := range entries {
		if e.Bucket != BucketDropped {
			status = StatusPending
		}
	}
	f.rows[rowKey(kind, version)] = &Row{Kind: kind, Version: version, Status: status, Entries: entries}
	return nil
}

func (f *fakeLedger) RowsWithStatus(kind string, status Status) ([]Row, error) {
	var out []Row
	for _, r := range f.kindRows(kind) {
		if r.Status == status {
			out = append(out, *r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return cmpVer(parseVer(out[i].Version), parseVer(out[j].Version)) > 0
	})
	return out, nil
}

func (f *fakeLedger) RequeueSnapshot(snap Row) (Status, bool, error) {
	r, ok := f.rows[rowKey(snap.Kind, snap.Version)]
	if !ok || r.Status != StatusDispatched || r.DispatchGen != snap.DispatchGen || !sameTimePtr(r.DispatchedAt, snap.DispatchedAt) {
		return "", false, nil
	}
	next := StatusPending
	if r.Attempts+1 >= 3 {
		next = StatusFailed
	}
	r.Status = next
	r.Attempts++
	r.DispatchedAt = nil
	return next, true, nil
}

func sameTimePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (f *fakeLedger) Close() error {
	f.closed = true
	return nil
}

func (f *fakeLedger) dispatch(kind, version string, at time.Time, gen int64) {
	r := f.rows[rowKey(kind, version)]
	s := at.UTC().Format("2006-01-02T15:04:05.000Z")
	r.Status = StatusDispatched
	r.DispatchedAt = &s
	r.DispatchGen = gen
}

func (f *fakeLedger) count(kind string) int {
	return len(f.kindRows(kind))
}

func (f *fakeLedger) get(kind, version string) *Row {
	return f.rows[rowKey(kind, version)]
}

func strPtr(s string) *string {
	return &s
}

func versionsOf(report CheckReport) []string {
	out := []string{}
	for _, p := range report.Pending {
		out = append(out, p.Version)
	}
	return out
}

func checkFromFeed(l Ledger, kind string, all []Section, installed, since *string) (CheckReport, error) {
	target, ok := latestVersion(all)
	if !ok {
		return CheckReport{}, errors.New("fixture has no version")
	}
	return check(l, kind, all, installed, since, target, time.Now(), func(string) {})
}

func containsString(list []string, s string) bool { return slices.Contains(list, s) }
