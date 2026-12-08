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
		return LocalFSFixture{FS: fake, Root: root, Symlink: fake.Symlink}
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
