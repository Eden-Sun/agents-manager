package quota

import (
	"reflect"
	"testing"
)

func TestEmptySnapshotIncludesMuseForEachHost(t *testing.T) {
	e := newTestEnv(t)
	got := e.s.Snapshot([]string{"local", "fake-host"})
	want := map[string]any{"kinds": map[string]any{
		"claude": nil, "codex": nil, "grok": nil, "agy": nil, "muse": nil,
		"fake-host/claude": nil, "fake-host/codex": nil, "fake-host/grok": nil, "fake-host/agy": nil, "fake-host/muse": nil,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot = %#v, want %#v", got, want)
	}
}
