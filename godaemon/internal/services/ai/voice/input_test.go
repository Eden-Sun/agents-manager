package voice

import (
	"encoding/hex"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseID(t *testing.T) {
	got, err := ParseID([]byte("00112233-4455-4677-8899-AABBCCDDEEFF"))
	if err != nil || got != "00112233-4455-4677-8899-aabbccddeeff" {
		t.Fatalf("got %q %v", got, err)
	}
	for _, ok := range []string{"00112233-4455-4677-9899-aabbccddeeff", "00112233-4455-4677-a899-aabbccddeeff", "00112233-4455-4677-B899-aabbccddeeff"} {
		if _, err := ParseID([]byte(ok)); err != nil {
			t.Fatal(ok)
		}
	}
	for _, bad := range []string{"", "not-a-uuid", "00112233-4455-3677-8899-aabbccddeeff", "00112233-4455-4677-c899-aabbccddeeff", "00112233-4455-4677-7899-aabbccddeeff", "00112233x4455-4677-8899-aabbccddeeff", "00112233-4455x4677-8899-aabbccddeeff", "00112233-4455-4677x8899-aabbccddeeff", "00112233-4455-4677-8899xaabbccddeeff", "00112233-4455-4677-8899-aabbccddeefg", "00112233-4455-4677-8899-aabbccddeeff0", "00112233a4455-4677-8899-aabbccddeeff"} {
		if _, err := ParseID([]byte(bad)); err != ErrInvalidRequestID {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestKeywordsDropSecretsPathsAndDuplicates(t *testing.T) {
	if got := Keywords(" Voice Fixture ", "Test Project", "laptop"); !reflect.DeepEqual(got, []string{"Voice Fixture", "Test Project", "herdr", "AG Man", "SQLite", "laptop"}) {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "  ", strings.Repeat("字", 49), "a\tb", "a<b", "a>b", "a/b", `a\b`, "sk-123", "my API_KEY", "token=1", "Bearer x", "password", "Secret"} {
		if got := Keywords(bad, "HERDR", "laptop"); !reflect.DeepEqual(got, []string{"HERDR", "AG Man", "SQLite", "laptop"}) {
			t.Fatalf("%q -> %v", bad, got)
		}
	}
	if got := Keywords(strings.Repeat("字", 48), "x\n", "laptop"); len(got) != 5 || got[0] != strings.Repeat("字", 48) {
		t.Fatal(got)
	}
	if got := Keywords("Herdr", "ag man", "local", "laptop", "a/b", "Laptop"); !reflect.DeepEqual(got, []string{"Herdr", "ag man", "SQLite", "laptop"}) {
		t.Fatal(got)
	}
}

func TestFingerprintSeparatesBotAndAudio(t *testing.T) {
	if ComputeFingerprint("ab", []byte("c")) == ComputeFingerprint("a", []byte("bc")) {
		t.Fatal("bot id and audio must be separated")
	}
	if fp := ComputeFingerprint("a", []byte("b")); hex.EncodeToString(fp[:]) != "59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138" {
		t.Fatal("sha256(bot id, 0, audio)")
	}
}

func TestReplayAndAdmissionSlot(t *testing.T) {
	rt := NewRuntime()
	fp := ComputeFingerprint("b", []byte{1})
	other := ComputeFingerprint("c", []byte{1})
	if _, ok := rt.Replay("x", fp); ok {
		t.Fatal("empty runtime")
	}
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
	if r, ok := rt.Replay("x", other); !ok || r.Err != ErrIDConflict {
		t.Fatal(r)
	}
	if _, ok := rt.Replay("y", fp); ok {
		t.Fatal("another id is not replayed")
	}
	a.Release()
	a.Release()
	if _, ok := rt.Replay("x", fp); ok {
		t.Fatal("released")
	}
	b, _ := rt.Acquire("x", fp)
	done := make(chan struct{})
	b.Cache(Result{Transcript: Transcript{RequestID: "x", Text: "t"}}, done)
	b.Release()
	if r, ok := rt.Replay("x", fp); !ok || r.Transcript.Text != "t" {
		t.Fatal(r, ok)
	}
	if r, ok := rt.Replay("x", other); !ok || r.Err != ErrIDConflict {
		t.Fatal(r)
	}
	if r, ok := b.CachedFor(); !ok || r.Transcript.Text != "t" {
		t.Fatal(r, ok)
	}
	now := time.Now()
	rt.Now = func() time.Time { return now.Add(ResultTTL) }
	if _, ok := b.CachedFor(); ok {
		t.Fatal("expired result")
	}
	if _, ok := rt.Replay("x", fp); ok {
		t.Fatal("expired result must not replay")
	}
	rt.Now = time.Now
	c, _ := rt.Acquire("z", fp)
	c.Cache(Result{Err: ErrUpstream}, done)
	close(done)
	deadline := time.Now().Add(4 * time.Second)
	for {
		rt.mu.Lock()
		_, still := rt.results["z"]
		rt.mu.Unlock()
		if !still {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("shutdown must drop cached results")
		}
		runtime.Gosched()
	}
}

func TestUploadSlotIsSingle(t *testing.T) {
	rt := NewRuntime()
	release, ok := rt.TryUpload()
	if !ok {
		t.Fatal("first")
	}
	if _, ok := rt.TryUpload(); ok {
		t.Fatal("second must be busy")
	}
	release()
	release()
	again, ok := rt.TryUpload()
	if !ok {
		t.Fatal("released")
	}
	again()
}

func TestErrorTable(t *testing.T) {
	for e, want := range map[AudioError][2]any{
		AudioEmpty:              {400, "empty_audio"},
		AudioTooLarge:           {413, "audio_too_large"},
		AudioInvalid:            {400, "invalid_audio"},
		AudioUnsupported:        {415, "unsupported_audio_format"},
		AudioTooLong:            {422, "audio_too_long"},
		AudioDurationUnverified: {422, "audio_duration_unverified"},
	} {
		got := FromAudio(e)
		if got.Status != want[0] || got.Code != want[1] || e.Error() != want[1] {
			t.Fatal(e, got)
		}
	}
	if b := ErrBusy.Body(); b["error"] != "voice_busy" || b["reason"] != "voice_busy" || ErrBusy.Error() != "voice_busy" {
		t.Fatal(b)
	}
}

func TestKeywordsCapHostNames(t *testing.T) {
	hosts := []string{"h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9"}
	if got := Keywords("bot", "project", hosts...); got[len(got)-1] != "h8" {
		t.Fatalf("got %v", got)
	}
}
