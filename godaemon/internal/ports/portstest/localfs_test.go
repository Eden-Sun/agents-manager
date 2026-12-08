package portstest

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var _ ports.LocalFS = (*FakeLocalFS)(nil)

func TestFakeLocalFSConformance(t *testing.T) {
	RunLocalFSConformance(t, func(t *testing.T) LocalFSFixture {
		fake := NewFakeLocalFS(NewCallLog())
		root := t.TempDir()
		fake.Mkdir(root)
		return LocalFSFixture{
			FS:      fake,
			Root:    root,
			Symlink: fake.Symlink,
			Mkfifo:  fake.Mkfifo,
			Mkdir: func(p string) error {
				fake.Mkdir(p)
				return nil
			},
		}
	})
}

func TestFakeLocalFSInjectedFaultsAndRecording(t *testing.T) {
	log := NewCallLog()
	fake := NewFakeLocalFS(log)
	root := "/fake/root"
	fake.Mkdir(root)
	ctx := context.Background()
	p := filepath.Join(root, "f")
	fake.Seed(p, []byte("seed"), 0o600)

	boom := errors.New("disk on fire")
	fake.Fail("read_file", p, boom)
	if _, err := fake.ReadFile(ctx, p, 0); !errors.Is(err, boom) {
		t.Fatalf("path-scoped fault not returned: %v", err)
	}
	fake.Fail("rename", "", boom)
	if err := fake.Rename(ctx, p, p+".2"); !errors.Is(err, boom) {
		t.Fatalf("op-scoped fault not returned: %v", err)
	}
	fake.SetErr(boom)
	if _, err := fake.Stat(ctx, p); !errors.Is(err, boom) {
		t.Fatalf("global fault not returned: %v", err)
	}
	if _, err := fake.ReadFile(ctx, p, 0); !errors.Is(err, boom) {
		t.Fatalf("global fault not returned for read: %v", err)
	}
	fake.SetErr(nil)

	if got := log.Snapshot(); len(got) == 0 || got[len(got)-1].Port != "local_fs" {
		t.Fatalf("calls not recorded in CallLog: %+v", got)
	}
	if fake.PortMode() != ports.ModeReplay {
		t.Fatalf("fake must report replay mode")
	}
	if _, err := fake.ReadFile(ctx, filepath.Join(root, "absent"), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing read err = %v, want ErrNotExist", err)
	}
}

func TestFakeLocalFSResolvesIntermediateSymlinksAndSelfRename(t *testing.T) {
	fake := NewFakeLocalFS(NewCallLog())
	fake.Mkdir("/r/real")
	fake.Seed("/r/real/f", []byte("x"), 0o600)
	if err := fake.Symlink("real", "/r/link"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := fake.ReadFile(ctx, "/r/link/f", 0)
	if err != nil || string(got) != "x" {
		t.Fatalf("through intermediate link = %q, %v", got, err)
	}
	if err := fake.Rename(ctx, "/r/real/f", "/r/real/f"); err != nil {
		t.Fatal(err)
	}
	if got, err := fake.ReadFile(ctx, "/r/real/f", 0); err != nil || string(got) != "x" {
		t.Fatalf("self rename deleted the file: %q, %v", got, err)
	}
	if _, err := fake.ReadFile(ctx, "/r/link/absent", 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("absent through link err = %v", err)
	}
}
