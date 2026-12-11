package voice

import (
	"reflect"
	"testing"
)

func TestParseID(t *testing.T) {
	got, err := ParseID([]byte("00112233-4455-4677-8899-AABBCCDDEEFF"))
	if err != nil || got != "00112233-4455-4677-8899-aabbccddeeff" {
		t.Fatalf("got %q %v", got, err)
	}
	for _, bad := range []string{"", "00112233-4455-3677-8899-aabbccddeeff", "00112233-4455-4677-c899-aabbccddeeff", "00112233x4455-4677-8899-aabbccddeeff", "00112233-4455-4677-8899-aabbccddeefg"} {
		if _, err := ParseID([]byte(bad)); err != ErrInvalidRequestID {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestKeywords(t *testing.T) {
	got := Keywords(" Voice Fixture ", "sk-secret")
	want := []string{"Voice Fixture", "herdr", "AG Man", "SQLite", "m4p"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := Keywords("herdr", "a/b"); !reflect.DeepEqual(got, []string{"herdr", "AG Man", "SQLite", "m4p"}) {
		t.Fatalf("got %v", got)
	}
}

func TestReplay(t *testing.T) {
	rt := NewRuntime()
	fp := ComputeFingerprint("b", []byte{1})
	a, err := rt.Acquire("x", fp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Acquire("y", fp); err != ErrBusy {
		t.Fatal(err)
	}
	if r, ok := rt.Replay("x", fp); !ok || r.Err != ErrInProgress {
		t.Fatal(r)
	}
	if r, ok := rt.Replay("x", ComputeFingerprint("c", []byte{1})); !ok || r.Err != ErrIDConflict {
		t.Fatal(r)
	}
	a.Release()
	if _, ok := rt.Replay("x", fp); ok {
		t.Fatal("stale")
	}
}
