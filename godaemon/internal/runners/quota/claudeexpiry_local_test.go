package quota

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestMissingOrUnreadableCredentialsFileReadsAsNoExpiry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fsys := localfs.New()
	ctx := context.Background()
	if _, ok := ReadLocalExpiry(ctx, fsys, dir); ok {
		t.Fatal("missing file: want no expiry")
	}
	cred := filepath.Join(dir, ".credentials.json")
	write := func(s string) {
		if err := os.WriteFile(cred, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"claudeAiOauth":{"expiresAt":123}}`)
	if _, ok := ReadLocalExpiry(ctx, fsys, dir); ok {
		t.Fatal("only expiresAt present: want no expiry (refreshTokenExpiresAt is the source)")
	}
	write(`{"claudeAiOauth":{"refreshTokenExpiresAt":1795363200000}}`)
	if got, ok := ReadLocalExpiry(ctx, fsys, dir); !ok || got != 1795363200000 {
		t.Fatalf("got %d, %v; want 1795363200000", got, ok)
	}
	if err := os.WriteFile(cred, []byte{0xff, 0xfe, '{'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadLocalExpiry(ctx, fsys, dir); ok {
		t.Fatal("invalid UTF-8: want no expiry (Rust read_to_string fails)")
	}
}
