package clihooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

type statDeniedFS struct{ ports.LocalFS }

func (f statDeniedFS) Stat(context.Context, string) (fs.FileInfo, error) {
	return nil, fs.ErrPermission
}

func TestUpdateFileStatFailureDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
		t.Fatal(err)
	}
	changed, err := UpdateFile(context.Background(), statDeniedFS{localfs.New()}, path, func(string) (string, bool, error) {
		return "replacement", true, nil
	})
	if changed || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("changed=%v error=%v", changed, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil || string(contents) != "original" {
		t.Fatalf("file changed: %q %v", contents, err)
	}
}

func TestTrustAndHooksConcurrentUpdatesKeepEveryKey(t *testing.T) {
	ctx := context.Background()
	files := localfs.New()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errs := make(chan error, 400)
	var wg sync.WaitGroup
	for _, side := range []string{"trust", "hook"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 200 {
				key := fmt.Sprintf("%s-%03d", side, i)
				merge := func(existing string) (string, bool, error) {
					var data map[string]any
					if err := json.Unmarshal([]byte(existing), &data); err != nil {
						return "", false, err
					}
					data[key] = i
					next, err := json.Marshal(data)
					return string(next), true, err
				}
				var changed bool
				var err error
				if side == "trust" {
					changed, err = trust.UpdateFile(ctx, files, path, merge)
				} else {
					changed, err = UpdateFile(ctx, files, path, merge)
				}
				if err == nil && !changed {
					err = fmt.Errorf("%s did not write", key)
				}
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("update: %v", err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data) != 400 {
		t.Errorf("got %d keys, want 400", len(data))
	}
	for _, side := range []string{"trust", "hook"} {
		for i := range 200 {
			key := fmt.Sprintf("%s-%03d", side, i)
			if data[key] != float64(i) {
				t.Errorf("missing or changed %s: %v", key, data[key])
			}
		}
	}
}
