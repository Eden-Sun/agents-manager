package webpush

import (
	"context"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestAnUnparseableStateFileIsKeptAsideBeforeItIsReplaced(t *testing.T) {
	dir, ctx, lfs := t.TempDir(), context.Background(), localfs.New()
	damagedSubs, damagedKey := `[{"endpoint":"https://push.example/a"`, `{"private_key":"AAAA`
	if err := os.WriteFile(subsPath(dir), []byte(damagedSubs), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vapidPath(dir), []byte(damagedKey), 0o600); err != nil {
		t.Fatal(err)
	}
	if subs, err := readSubs(ctx, lfs, dir); err != nil || len(subs) != 0 {
		t.Fatalf("an unparseable list still reads as empty: %v %v", subs, err)
	}
	if err := saveSubs(ctx, lfs, dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateKey(ctx, lfs, dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{subsPath(dir): damagedSubs, vapidPath(dir): damagedKey} {
		got, err := os.ReadFile(path + ".unparseable")
		if err != nil || string(got) != want {
			t.Fatalf("%s: the damaged content is gone: %q %v", path, got, err)
		}
	}
	if err := os.WriteFile(subsPath(dir), []byte("again"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = readSubs(ctx, lfs, dir)
	if got, _ := os.ReadFile(subsPath(dir) + ".unparseable"); string(got) != damagedSubs {
		t.Fatalf("the first kept copy is not overwritten: %q", got)
	}
}
