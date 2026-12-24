package claudeapi

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type appendDuringTrim struct {
	ports.LocalFS
	during func()
}

func (f *appendDuringTrim) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	if hook := f.during; hook != nil {
		f.during = nil
		hook()
	}
	return f.LocalFS.WriteFileAtomic(ctx, path, data, mode)
}

func TestASpendLineAppendedWhileTheFileIsBeingTrimmedIsNotLost(t *testing.T) {
	dir := t.TempDir()
	clock := portstest.NewFakeClock(1_794_000_000_000)
	files := &appendDuringTrim{LocalFS: localfs.New()}
	log := &SpendLog{Files: files, Clock: clock, Path: SpendPath(dir)}
	other := &SpendLog{Files: localfs.New(), Clock: clock, Path: log.Path}
	if err := os.MkdirAll(filepath.Dir(log.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"at":"2020-01-01T00:00:00.000Z","microusd":1}` + "\n"
	if err := os.WriteFile(log.Path, []byte(strings.Repeat(old, SpendTrimBytes/len(old)+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	now := clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	done := make(chan error, 1)
	files.during = func() {
		go func() { done <- other.Append(context.Background(), map[string]any{"at": now, "microusd": 777}) }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err := log.Append(context.Background(), map[string]any{"at": now, "microusd": 3}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"microusd":777`) || !strings.Contains(string(raw), `"microusd":3`) {
		t.Fatalf("a spend line written during the trim is gone: %q", raw)
	}
}
