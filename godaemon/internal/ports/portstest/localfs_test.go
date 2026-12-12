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
			Link: func(old, new string) error {
				fake.Seed(new, nil, 0o600)
				fake.SetLinks(old, 2)
				fake.SetLinks(new, 2)
				return nil
			},
			Mkfifo: fake.Mkfifo,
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

func TestFakeLocalFSLetsContentAndIdentityChangeBetweenReads(t *testing.T) {
	fake := NewFakeLocalFS(NewCallLog())
	p := "/a/sessions/r.jsonl"
	fake.Seed(p, []byte("first"), 0o600)
	ctx := context.Background()
	h, err := fake.OpenRegular(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := h.Stat(ctx)
	fake.AfterRead(p, func() { fake.SetData(p, []byte("second!")) })
	if got, _ := h.ReadAt(ctx, 0, 100); string(got) != "first" {
		t.Fatalf("first read = %q", got)
	}
	if got, _ := h.ReadAt(ctx, 0, 100); string(got) != "second!" {
		t.Fatalf("second read = %q", got)
	}
	after, _ := h.Stat(ctx)
	if after.Instance != before.Instance || after.Mtime == before.Mtime || after.Ctime == before.Ctime || after.Len != 7 {
		t.Fatalf("before %+v after %+v", before, after)
	}
	want := ports.FileStat{Len: 7, Mode: 0o600, Instance: ports.FileInstance{Known: true, Dev: 9, Ino: 8}, Mtime: ports.FileTime{Sec: 1, Nsec: 2}, Ctime: ports.FileTime{Sec: 3, Nsec: 4}}
	fake.SetIdentity(p, want.Instance, want.Mtime, want.Ctime)
	if got, err := fake.StatIdentity(ctx, p); err != nil || got != want {
		t.Fatalf("identity = %+v, %v", got, err)
	}
}

func TestFakeAtomicCheckCanReadAndRejectTheCurrentFile(t *testing.T) {
	f := NewFakeLocalFS(NewCallLog())
	f.Mkdir("/config")
	f.Seed("/config/config.toml", []byte("old"), 0600)
	ctx := context.Background()
	reject := errors.New("changed")
	err := f.WriteFileAtomicChecked(ctx, "/config/config.toml", []byte("new"), 0600, func() error {
		b, err := f.ReadFile(ctx, "/config/config.toml", 0)
		if err != nil {
			return err
		}
		if string(b) != "old" {
			return errors.New("unexpected contents")
		}
		return reject
	})
	if !errors.Is(err, reject) {
		t.Fatalf("err=%v", err)
	}
	b, err := f.ReadFile(ctx, "/config/config.toml", 0)
	if err != nil || string(b) != "old" {
		t.Fatalf("disk=%q err=%v", b, err)
	}
}
