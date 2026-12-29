package quota

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func decodedMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func TestAgyStatuslineBucketAcceptsOnlyKnownNames(t *testing.T) {
	for raw, want := range map[string]string{
		`{"quota_bucket":"claude_gpt"}`:       "claude_gpt",
		`{"quota_bucket":"  gemini_weekly "}`: "gemini_weekly",
		`{"quota_bucket":"gemini-4-argon"}`:   "",
		`{"quota_bucket":7}`:                  "",
		`{}`:                                  "",
	} {
		name, ok := AgyStatuslineBucket(decodedMap(t, raw))
		if ok != (want != "") || name != want {
			t.Errorf("%s: %q %v, want %q", raw, name, ok, want)
		}
	}
}

func TestAgyStatuslineWindowReadsTheNamedBucketOrNothing(t *testing.T) {
	quota := decodedMap(t, `{"claude_gpt":{"remaining_fraction":0.25,"reset_time":"2026-12-29T10:00:00Z"},"gemini":{"remaining_fraction":1.5}}`)
	w, ok := AgyStatuslineWindow("claude_gpt", quota)
	if !ok || w.UsedPct != 75 || w.ResetsAt == nil || *w.ResetsAt != "2026-12-29T10:00:00Z" {
		t.Fatalf("%+v %v", w, ok)
	}
	for _, c := range []struct {
		bucket string
		quota  map[string]any
	}{
		{"gemini", quota},
		{"claude_gpt_weekly", quota},
		{"claude_gpt", nil},
		{"gemini_weekly", map[string]any{"gemini_weekly": "x"}},
	} {
		if w, ok := AgyStatuslineWindow(c.bucket, c.quota); ok || w != nil {
			t.Errorf("%s: %+v", c.bucket, w)
		}
	}
}

func TestPoolViewWithBucketPicksTheBucketAndFallsBackSilently(t *testing.T) {
	claude := "claude-opus-5-6"
	gemini := "gemini-3.8-flash-high"
	cgpt, gem, unknown := AgyClaudeGPTBucket, AgyGeminiBucket, "gemini-4-argon"
	q := &Quota{FiveHour: &Window{UsedPct: 10}, ClaudeGPTFiveHour: &Window{UsedPct: 90}}
	if v := PoolViewWithBucket("agy", &gemini, &cgpt, q); v.FiveHour == nil || v.FiveHour.UsedPct != 90 {
		t.Fatalf("claude_gpt bucket must pick the claude_gpt window: %+v", v.FiveHour)
	}
	if v := PoolViewWithBucket("agy", &claude, &gem, q); v.FiveHour == nil || v.FiveHour.UsedPct != 10 {
		t.Fatalf("gemini bucket must keep the gemini window even for a claude model: %+v", v.FiveHour)
	}
	if v := PoolViewWithBucket("agy", &gemini, &unknown, q); v.FiveHour.UsedPct != PoolView("agy", &gemini, q).FiveHour.UsedPct {
		t.Fatal("an unknown bucket must fall back to the model guess")
	}
	if v := PoolViewWithBucket("agy", &claude, nil, q); v.FiveHour.UsedPct != 90 {
		t.Fatal("no bucket must keep the model guess")
	}
	if v := PoolViewWithBucket("claude", &claude, &cgpt, q); v.FiveHour.UsedPct != 10 {
		t.Fatal("only agy has buckets")
	}
}
