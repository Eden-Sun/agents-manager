package quota

import (
	"context"
	"testing"
)

func TestClaudeRefreshSkipsWhenKindDisabled(t *testing.T) {
	t.Parallel()
	d := ClaudeDeps{KindDisabled: func(context.Context, string) bool { return true }}
	ok, err := d.RefreshClaude(context.Background(), "m4p")
	if ok || err != nil {
		t.Fatalf("ok=%v err=%v, want (false, nil) with no deps touched", ok, err)
	}
}

func TestLoginExpirySkipsWhenKindDisabled(t *testing.T) {
	t.Parallel()
	l := NewLoginExpiry(ExpiryDeps{KindDisabled: func(context.Context, string) bool { return true }})
	l.refresh(context.Background(), "m4p", true)
}

func TestCodexRefreshSkipsWhenKindDisabled(t *testing.T) {
	t.Parallel()
	d := CodexDeps{KindDisabled: func(context.Context, string) bool { return true }}
	ok, err := d.RefreshCodex(context.Background(), "m4p")
	if ok || err != nil {
		t.Fatalf("ok=%v err=%v, want (false, nil) with no deps touched", ok, err)
	}
}
