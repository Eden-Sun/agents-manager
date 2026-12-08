package promptcache

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func ip(v int64) *int64 { return &v }

var rolloutLines = []string{
	`{"timestamp":"2026-09-28T14:35:12.000Z","ordinal":3,"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
	`{"timestamp":"2026-09-28T14:35:13.100Z","ordinal":4,"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex"}}}`,
	`{"timestamp":"2026-09-28T14:35:32.249Z","ordinal":18,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":13547,"cached_input_tokens":11008,"cache_write_input_tokens":0,"output_tokens":267,"reasoning_output_tokens":126,"total_tokens":13814},"last_token_usage":{"input_tokens":13547,"cached_input_tokens":11008,"cache_write_input_tokens":0,"output_tokens":267,"reasoning_output_tokens":126,"total_tokens":13814},"model_context_window":258400},"rate_limits":{"limit_id":"codex","primary":{"used_percent":8.0,"window_minutes":300,"resets_at":1790622294}}}}`,
	`{"timestamp":"2026-09-28T14:35:40.856Z","ordinal":25,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":31214,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":552,"reasoning_output_tokens":322,"total_tokens":31766},"last_token_usage":{"input_tokens":17667,"cached_input_tokens":13056,"cache_write_input_tokens":0,"output_tokens":285,"reasoning_output_tokens":196,"total_tokens":17952},"model_context_window":258400},"rate_limits":{"limit_id":"codex"}}}`,
	`{"timestamp":"2026-09-28T14:35:41.000Z","ordinal":26,"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"token_count 不是這行"}]}}`,
}

var rollout = strings.Join(rolloutLines, "\n") + "\n"

func ms(t *testing.T, s string) int64 {
	t.Helper()
	tm, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return tm.UnixMilli()
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheLastTokenCountInARealRolloutIsRead(t *testing.T) {
	u, ok := LastTokenCount(rollout)
	want := CodexUsage{AtMs: ms(t, "2026-09-28T14:35:40.856Z"), Input: 17667, Cached: 13056, Window: 258400}
	if !ok || u != want {
		t.Fatalf("last = %+v,%v want %+v", u, ok, want)
	}
	if _, ok := LastTokenCount(`{"timestamp":"2026-09-28T14:35:13.100Z","type":"event_msg","payload":{"type":"token_count","info":null}}`); ok {
		t.Fatal("info null 不算讀數")
	}
	if _, ok := ParseTokenCount(`{"timestamp":"2026-09-28T14:35:32.249Z","type":"event_msg","payload":{"type":"token_cou`); ok {
		t.Fatal("截斷的 JSON 不算讀數")
	}
	if _, ok := LastTokenCount(""); ok {
		t.Fatal("空文字沒有讀數")
	}
}

func TestATokenCountOlderThanTheTailIsStillFound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	filler := `{"type":"response_item","payload":{"output":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
	var b strings.Builder
	b.WriteString(rollout)
	for i := 0; i < TailBytes/len(filler)+10; i++ {
		b.WriteString(filler)
	}
	writeFile(t, path, b.String())
	tail, end, err := ReadNew(context.Background(), localfs.New(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := LastTokenCount(tail); ok {
		t.Fatal("檔尾裡沒有 token_count")
	}
	got, gotOK := LastTokenCountBefore(context.Background(), localfs.New(), path, end)
	want, wantOK := LastTokenCount(rollout)
	if got != want || gotOK != wantOK {
		t.Fatalf("往前找到 %+v,%v want %+v,%v", got, gotOK, want, wantOK)
	}
}

func TestRolloutIsReadIncrementallyAndNeverFromTheMiddleOfALine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	lines := rolloutLines
	half := lines[3][:40]
	writeFile(t, path, lines[0]+"\n"+lines[1]+"\n"+lines[2]+"\n"+half)
	t1, off1, err := ReadNew(context.Background(), localfs.New(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := LastTokenCount(t1); u.Input != 13547 {
		t.Fatalf("first input = %d", u.Input)
	}
	if want := uint64(len(lines[0]) + len(lines[1]) + len(lines[2]) + 3); off1 != want {
		t.Fatalf("off1 = %d want %d", off1, want)
	}
	if t2, off2, _ := ReadNew(context.Background(), localfs.New(), path, off1); t2 != "" || off2 != off1 {
		t.Fatalf("半行不讀：%q %d", t2, off2)
	}
	writeFile(t, path, lines[0]+"\n"+lines[1]+"\n"+lines[2]+"\n"+lines[3]+"\n")
	t2, off2, err := ReadNew(context.Background(), localfs.New(), path, off1)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(t2, "\n"); n != 1 {
		t.Fatalf("lines = %d", n)
	}
	if u, _ := LastTokenCount(t2); u.Input != 17667 {
		t.Fatalf("second input = %d", u.Input)
	}
	if fi, _ := os.Stat(path); off2 != uint64(fi.Size()) {
		t.Fatalf("off2 = %d want %d", off2, fi.Size())
	}
	writeFile(t, path, lines[2]+"\n")
	t3, _, _ := ReadNew(context.Background(), localfs.New(), path, off2)
	if u, _ := LastTokenCount(t3); u.Input != 13547 {
		t.Fatalf("rotated input = %d", u.Input)
	}
	var big strings.Builder
	for big.Len() < TailBytes*2 {
		big.WriteString(lines[0] + "\n")
	}
	big.WriteString(lines[3] + "\n")
	writeFile(t, path, big.String())
	t4, off4, err := ReadNew(context.Background(), localfs.New(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(t4)) > TailBytes {
		t.Fatalf("tail too long: %d", len(t4))
	}
	if u, _ := LastTokenCount(t4); u.Input != 17667 {
		t.Fatalf("tail input = %d", u.Input)
	}
	if off4 != uint64(big.Len()) {
		t.Fatalf("off4 = %d want %d", off4, big.Len())
	}
}

func TestReadRolloutTokensReadsLatestTotalAndContextTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-read.jsonl")
	writeFile(t, path, `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50000,"cached_input_tokens":40000,"output_tokens":1500},"last_token_usage":{"input_tokens":12000,"cached_input_tokens":10000,"output_tokens":300},"model_context_window":258400}}}`+"\n")
	total, ctx, ok := ReadRolloutTokens(context.Background(), localfs.New(), path)
	if !ok || total != (CodexTotalUsage{Input: 50000, Cached: 40000, Output: 1500}) || ctx != 12000 {
		t.Fatalf("got %+v ctx=%d ok=%v", total, ctx, ok)
	}
}

func TestReadRolloutTokensFollowsASymlinkedSessionsDirLikeRust(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "shared")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(real, "r.jsonl"), `{"timestamp":"2026-11-21T10:00:00.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":9},"last_token_usage":{"input_tokens":3},"model_context_window":100}}}`+"\n")
	if err := os.Symlink(real, filepath.Join(root, "sessions")); err != nil {
		t.Skip(err)
	}
	total, used, ok := ReadRolloutTokens(context.Background(), localfs.New(), filepath.Join(root, "sessions", "r.jsonl"))
	if !ok || total.Input != 9 || used != 3 {
		t.Fatal(total, used, ok)
	}
}
