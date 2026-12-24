package agylive

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
)

func TestACompactionThatCouldNotBeWrittenIsAppliedOnTheNextLookAtTheSameScreen(t *testing.T) {
	f, ctx := newFx(t), context.Background()
	f.live.Compactions = statusline.NewCompactions()
	screen := "12 steps summarized · context 404.9k → ~23.0k (3.3k summary)\n"
	seed := `{"context_window":{"context_window_size":1000000,"used_percentage":40}}`
	if err := f.st.WriteStatusJSON(ctx, "rk", seed); err != nil {
		t.Fatal(err)
	}
	if f.live.CorrectRuntimeFromScreen(ctx, failingStatus{f.st}, "rk", screen) {
		t.Fatal("a failed write is not a correction")
	}
	if !f.live.CorrectRuntimeFromScreen(ctx, f.st, "rk", screen) || s(f.run(t, "rk").StatusJSON) == seed {
		t.Fatal("the same compaction line is applied once the write works")
	}
	if f.live.CorrectRuntimeFromScreen(ctx, f.st, "rk", screen) {
		t.Fatal("a recorded compaction is not applied twice")
	}
}
