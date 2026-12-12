package buildremote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var errInjected = errors.New("injected failure")

type faultFS struct {
	ports.LocalFS
	cfgPath string
	step    string
	stuck   bool
	onLock  func()
}

func (f *faultFS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if f.step == "created" && strings.HasSuffix(path, ".tmp") {
		return nil, errInjected
	}
	h, err := f.LocalFS.OpenAppendPrivate(ctx, path)
	if err != nil || !strings.HasSuffix(path, ".tmp") {
		return h, err
	}
	return faultHandle{AppendHandle: h, step: f.step}, nil
}

func (f *faultFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if f.step == "renamed" && strings.HasSuffix(oldPath, ".tmp") {
		return errInjected
	}
	return f.LocalFS.Rename(ctx, oldPath, newPath)
}

func (f *faultFS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	if f.step == "config" && path == f.cfgPath {
		return errInjected
	}
	return f.LocalFS.WriteFileAtomic(ctx, path, data, mode)
}

func (f *faultFS) Remove(ctx context.Context, path string) error {
	if f.stuck {
		return errInjected
	}
	if f.step == "cleanup" && strings.HasPrefix(filepath.Base(path), remotecargo.PasswordFileName) {
		return errInjected
	}
	return f.LocalFS.Remove(ctx, path)
}

func (f *faultFS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if f.onLock != nil {
		f.onLock()
	}
	return f.LocalFS.LockExclusive(ctx, path)
}

type faultHandle struct {
	ports.AppendHandle
	step string
}

func (h faultHandle) Append(ctx context.Context, data []byte) error {
	if h.step == "written" {
		return errInjected
	}
	return h.AppendHandle.Append(ctx, data)
}

func (h faultHandle) Sync(ctx context.Context) error {
	if h.step == "synced" {
		return errInjected
	}
	return h.AppendHandle.Sync(ctx)
}

func passwordNames(files []pwFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.name)
	}
	return out
}

func TestPutSettingsRollsBackOrFinishesAtEveryStepAndKeepsConfigAndPasswordPaired(t *testing.T) {
	for _, step := range []string{"created", "written", "synced", "renamed", "config", "cleanup"} {
		for _, stuck := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stuck=%t", step, stuck), func(t *testing.T) {
				dir := t.TempDir()
				f := &faultFS{LocalFS: localfs.New(), cfgPath: cfgPathIn(dir)}
				store := startRuntime(t, dir, f, nil)
				seedRemote(t, store, "old-host", "")
				if err := os.WriteFile(filepath.Join(dir, remotecargo.PasswordFileName), []byte(remotecargo.TargetOf(config.BuildRemoteCfg{Host: "old-host", User: ""}).PasswordRecord("old-pw")), 0o600); err != nil {
					t.Fatal(err)
				}

				f.step, f.stuck = step, stuck
				w := putJSON(t, enabled(map[string]any{"password": "new-pw"}))
				f.step, f.stuck = "", false

				for _, pf := range passwordFiles(t, dir) {
					if pf.mode != 0o600 {
						t.Fatalf("password file %s has mode %o after a failed step, want 0600", pf.name, pf.mode)
					}
				}
				host, secret := pairOnDisk(t, dir)
				if step == "cleanup" {
					if w.Code != http.StatusOK {
						t.Fatalf("a failed cleanup after the commit still answers 200, got %d: %s", w.Code, w.Body)
					}
					if host != "new-host" || secret != "new-pw" {
						t.Fatalf("committed pair = (%q, %q), want (new-host, new-pw)", host, secret)
					}
				} else {
					if w.Code != http.StatusBadGateway || decodeBody(t, w)["error"] != "upstream" {
						t.Fatalf("status = %d, want 502 upstream: %s", w.Code, w.Body)
					}
					if host != "old-host" || secret != "old-pw" {
						t.Fatalf("pair after a failed %s = (%q, %q), want the old (old-host, old-pw)", step, host, secret)
					}
					if !stuck && !slices.Equal(passwordNames(passwordFiles(t, dir)), []string{remotecargo.PasswordFileName}) {
						t.Fatalf("a failed %s must clean up what it staged, files = %v", step, passwordFiles(t, dir))
					}
				}

				w = putJSON(t, enabled(map[string]any{"host": "newer-host", "password": "newer-pw"}))
				if w.Code != http.StatusOK {
					t.Fatalf("the next save after a %s failure: status = %d: %s", step, w.Code, w.Body)
				}
				host, secret = pairOnDisk(t, dir)
				if host != "newer-host" || secret != "newer-pw" {
					t.Fatalf("pair after the next save = (%q, %q), want (newer-host, newer-pw)", host, secret)
				}
				files := passwordFiles(t, dir)
				if len(files) != 1 || files[0].mode != 0o600 || !strings.HasPrefix(files[0].name, remotecargo.PasswordFileName+".") {
					t.Fatalf("the next save must leave exactly one private id file, got %v", files)
				}
			})
		}
	}
}
