package muse

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTokenUsageCostMicrousdUsesGivenPrices(t *testing.T) {
	u := TokenUsage{Input: 1_000_000, CacheCreation: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	want := int64(70_000 + 70_000 + 2_000 + 350_000)
	if got := u.CostMicrousd(); got != want {
		t.Fatalf("cost = %d, want %d", got, want)
	}
	if got := (TokenUsage{}).CostMicrousd(); got != 0 {
		t.Fatalf("empty cost = %d, want 0", got)
	}
}

func TestUsageTallySumsTranscriptUsageIncrementally(t *testing.T) {
	files := map[string][]byte{
		"/x/a.jsonl": []byte(
			`{"type":"assistant","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":1000,"output_tokens":40}}}` + "\n" +
				`{"type":"user","message":{"content":"hi"}}` + "\n" +
				`{"type":"assistant","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":20,"output_tokens":3}}}` + "\n" +
				`{"type":"assistant","message":{"usage":{"input_tokens":999`,
		),
		"/x/b.jsonl": []byte(`{"usage":{"input_tokens":7,"output_tokens":1}}` + "\n"),
	}
	var saved []byte
	tally := NewUsageTally(TallyDeps{
		ListFiles: func(context.Context) ([]string, error) { return []string{"/x/a.jsonl", "/x/b.jsonl"}, nil },
		Size:      func(_ context.Context, p string) (int64, error) { return int64(len(files[p])), nil },
		ReadSince: func(_ context.Context, p string, off int64, maxBytes int) ([]byte, error) {
			if off >= int64(len(files[p])) {
				return nil, nil
			}
			end := off + int64(maxBytes)
			if cap := off + 200; end > cap {
				end = cap
			}
			if end > int64(len(files[p])) {
				end = int64(len(files[p]))
			}
			return files[p][off:end], nil
		},
		Load: func() ([]byte, error) { return saved, nil },
		Save: func(b []byte) error { saved = b; return nil },
	})
	ctx := context.Background()
	got, err := tally.Refresh(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := TokenUsage{Input: 117, CacheCreation: 5, CacheRead: 1020, Output: 44}
	if got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	if saved == nil {
		t.Fatal("tally must persist its offsets")
	}
	again, err := tally.Refresh(ctx, time.Time{})
	if err != nil || again != want {
		t.Fatalf("second refresh = %+v err=%v, want %+v", again, err, want)
	}
	files["/x/a.jsonl"] = append(files["/x/a.jsonl"], []byte(`,"output_tokens":2}}}`+"\n")...)
	got, err = tally.Refresh(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Output != 46 {
		t.Fatalf("after append output = %d, want 46 (partial line completed)", got.Output)
	}
	if !strings.Contains(string(saved), "/x/a.jsonl") {
		t.Fatal("persisted state must key by path")
	}
}

func TestUsageTallyCountsOnlyEntriesAtOrAfterTheCutoff(t *testing.T) {
	files := map[string][]byte{
		"/x/a.jsonl": []byte(
			`{"timestamp":"2026-12-16T23:59:59.000Z","message":{"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n" +
				`{"timestamp":"2026-12-17T00:00:00.000Z","message":{"usage":{"input_tokens":10,"output_tokens":2}}}` + "\n" +
				`{"message":{"usage":{"input_tokens":100,"output_tokens":4}}}` + "\n" +
				`{"timestamp":"2026-12-17T08:00:00.000Z","message":{"usage":{"input_tokens":1000,"output_tokens":8}}}` + "\n",
		),
	}
	var saved []byte
	tally := NewUsageTally(TallyDeps{
		ListFiles: func(context.Context) ([]string, error) { return []string{"/x/a.jsonl"}, nil },
		Size:      func(_ context.Context, p string) (int64, error) { return int64(len(files[p])), nil },
		ReadSince: func(_ context.Context, p string, off int64, maxBytes int) ([]byte, error) {
			if off >= int64(len(files[p])) {
				return nil, nil
			}
			end := min(off+int64(maxBytes), int64(len(files[p])))
			return files[p][off:end], nil
		},
		Load: func() ([]byte, error) { return saved, nil },
		Save: func(b []byte) error { saved = b; return nil },
	})
	ctx := context.Background()
	since := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	all := TokenUsage{Input: 1111, Output: 15}
	want := TokenUsage{Input: 1010, Output: 10}

	got, err := tally.Refresh(ctx, time.Time{})
	if err != nil || got != all {
		t.Fatalf("unset cutoff = %+v err=%v, want %+v", got, err, all)
	}
	got, err = tally.Refresh(ctx, since)
	if err != nil || got != want {
		t.Fatalf("cutoff = %+v err=%v, want %+v (timestamp-less line excluded, 23:59:59 excluded)", got, err, want)
	}
	again, err := tally.Refresh(ctx, since)
	if err != nil || again != want {
		t.Fatalf("second refresh at same cutoff = %+v err=%v, want %+v", again, err, want)
	}
	got, err = tally.Refresh(ctx, time.Time{})
	if err != nil || got != all {
		t.Fatalf("clearing cutoff must rebuild everything: %+v err=%v, want %+v", got, err, all)
	}
	later := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	got, err = tally.Refresh(ctx, later)
	if err != nil || got != (TokenUsage{}) {
		t.Fatalf("cutoff after last entry = %+v err=%v, want zero", got, err)
	}
	if !strings.Contains(string(saved), "2026-12-17T09:00:00Z") {
		t.Fatalf("persisted state must record the cutoff, got %s", saved)
	}
}
