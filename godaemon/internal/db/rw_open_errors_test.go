package db

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRWNamesWhyItRefused(t *testing.T) {
	t.Parallel()
	if _, err := OpenRW(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file is reported as missing: %v", err)
	}
	odd := filepath.Join(t.TempDir(), "a?b")
	if err := os.Mkdir(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(odd), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRW(odd); err == nil || !strings.Contains(err.Error(), "無法組成 DSN") {
		t.Fatalf("a path that cannot be a DSN is refused before opening: %v", err)
	}
	junk := t.TempDir()
	if err := os.WriteFile(Path(junk), []byte(strings.Repeat("not a database ", 512)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRW(junk); err == nil || !strings.HasPrefix(err.Error(), "連線寫入資料庫") {
		t.Fatalf("a file sqlite cannot open fails at connect, not at the schema check: %v", err)
	}
}
