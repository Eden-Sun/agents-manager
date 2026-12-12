package schedules

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestUnclassifiedFallsBackToTheRules(t *testing.T) {
	if v, ok := (Unclassified{}).Classify(context.Background(), "已完成"); ok || v != "" {
		t.Fatalf("shadow model must not classify: %q %v", v, ok)
	}
}

func TestBaseNotPortedKeepsTheOccurrencePendingAndWarnsOncePerOccurrence(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	b := &BaseNotPorted{}
	b.Dispatch(context.Background(), "o1")
	b.Dispatch(context.Background(), "o1")
	b.Dispatch(context.Background(), "o2")
	if n := strings.Count(buf.String(), "base_snapshot_not_ported"); n != 2 {
		t.Fatalf("warnings = %d:\n%s", n, buf.String())
	}
}
