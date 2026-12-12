package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var pendingPorts = mergeTables(supPendingPorts, projPendingPorts, botsPendingPorts, lifePendingPorts, hostPendingPorts, miscPendingPorts)

func newHerdrClient(socket string) *herdr.Client {
	return herdr.NewClient(socket)
}

func newRuntimeSet(c *core) ports.RuntimeSet {
	replayHerdr, replayLLM := shadowReplayPorts()
	return ports.RuntimeSet{
		Mode:        ports.ModeReplay,
		DBContext:   shadowDB{conn: c.conn},
		Clock:       shadowClock{Clock: apibotcore.NewLiveClock()},
		BotLock:     shadowBotLock{BotLock: c.state.BotLocks},
		BgTasks:     shadowBgTasks{BgTasks: c.state.Background},
		HerdrPort:   replayHerdr,
		JudgeLLM:    replayLLM,
		HostExec:    c.deny,
		ProcEnv:     c.deny,
		LocalFS:     shadowFS{FS: localfs.New(), dir: c.shadowDir, path: c.shadowRoot, deny: c.deny},
		RuntimeMeta: runtimeMeta{c: c},
	}
}

type shadowClock struct{ ports.Clock }

func (shadowClock) PortMode() ports.Mode { return ports.ModeReplay }

type shadowBotLock struct{ ports.BotLock }

func (shadowBotLock) PortMode() ports.Mode { return ports.ModeReplay }

type shadowBgTasks struct{ ports.BgTasks }

func (shadowBgTasks) PortMode() ports.Mode { return ports.ModeReplay }

type runtimeMeta struct{ c *core }

func (runtimeMeta) PortMode() ports.Mode { return ports.ModeReplay }
func (m runtimeMeta) DataDir() string    { return m.c.shadowRoot }
func (m runtimeMeta) BotDir(botID ports.BotID) (string, error) {
	return ports.BotDirUnder(m.c.shadowRoot, botID)
}
func (m runtimeMeta) ExePath() string           { return m.c.opts.exe }
func (m runtimeMeta) ListenPort() uint16        { return m.c.opts.port }
func (m runtimeMeta) BootID() string            { return m.c.state.BootID() }
func (m runtimeMeta) Instance() string          { return m.c.instance }
func (m runtimeMeta) Isolated() bool            { return m.c.instance != "" }
func (m runtimeMeta) Shutdown() <-chan struct{} { return m.c.state.Shutdown() }

type denyPort struct {
	calls atomic.Int64
	mu    sync.Mutex
	by    map[string]int64
}

func (d *denyPort) refuse(what string) error {
	d.calls.Add(1)
	d.mu.Lock()
	if d.by == nil {
		d.by = map[string]int64{}
	}
	d.by[what]++
	d.mu.Unlock()
	return ports.NewPortError(ports.PortUnavailable, "shadow 模式不對外："+what)
}

func (d *denyPort) Calls() int64 { return d.calls.Load() }

func (d *denyPort) CallsFor(what string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.by[what]
}

func (*denyPort) PortMode() ports.Mode { return ports.ModeReplay }

func (d *denyPort) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	return ports.ExecResult{}, d.refuse("host exec")
}

func (d *denyPort) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return d.refuse("host write")
}

func (d *denyPort) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, d.refuse("host read")
}

func (d *denyPort) ExecSandboxed(context.Context, ports.SandboxSpec) (ports.ExecResult, error) {
	return ports.ExecResult{}, d.refuse("sandbox exec")
}

func (d *denyPort) ReadEnv(context.Context, ports.HostID, int32) (map[string]string, bool, error) {
	return nil, false, d.refuse("proc env")
}

func (d *denyPort) PostPush(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	return ports.PushHTTPResponse{}, d.refuse("web push")
}

func (d *denyPort) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, d.refuse("api http")
}

type shadowFS struct {
	*localfs.FS
	dir  *os.Root
	path string
	deny *denyPort
}

func (shadowFS) PortMode() ports.Mode { return ports.ModeReplay }

func (f shadowFS) rel(path string) (string, error) {
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		if rel, err := filepath.Rel(f.path, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel, nil
		}
	}
	return "", f.deny.refuse("寫入 shadow 目錄外的 " + path)
}

func (f shadowFS) confine(path string, err error) error {
	if err != nil && strings.Contains(err.Error(), "escapes from parent") {
		return f.deny.refuse("寫入經 symlink 逃出 shadow 目錄的 " + path)
	}
	return err
}

func (f shadowFS) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	h, err := f.dir.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return f.confine(path, err)
	}
	defer h.Close()
	if err := f.soleLink(h, path); err != nil {
		return err
	}
	return h.Chmod(mode.Perm())
}

func (f shadowFS) soleLink(h *os.File, path string) error {
	st, err := h.Stat()
	if err != nil {
		return err
	}
	if st.IsDir() {
		return nil
	}
	if !st.Mode().IsRegular() {
		return &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	if db.NlinkFile(h, st) != 1 {
		return f.deny.refuse("操作與 shadow 目錄外共用 inode 的硬連結 " + path)
	}
	return nil
}

func (f shadowFS) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	return f.confine(path, f.dir.MkdirAll(rel, perm.Perm()))
}

func (f shadowFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	from, err := f.rel(oldPath)
	if err != nil {
		return err
	}
	to, err := f.rel(newPath)
	if err != nil {
		return err
	}
	return f.confine(newPath, f.dir.Rename(from, to))
}

func (f shadowFS) Remove(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	return f.confine(path, f.dir.Remove(rel))
}

func (f shadowFS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	return f.writeFileAtomic(ctx, path, data, mode, nil)
}

func (f shadowFS) WriteFileAtomicChecked(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	return f.writeFileAtomic(ctx, path, data, mode, beforeRename)
}

func (f shadowFS) writeFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode, beforeRename func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rel, err := f.rel(path)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(rel), fmt.Sprintf(".%s.am-tmp.%d.%d", filepath.Base(rel), os.Getpid(), shadowTmpSeq.Add(1)))
	h, err := f.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return f.confine(path, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = f.dir.Remove(tmp)
		}
	}()
	if _, err := h.Write(data); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Chmod(mode.Perm()); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Sync(); err != nil {
		_ = h.Close()
		return err
	}
	if err := h.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := f.dir.Rename(tmp, rel); err != nil {
		return f.confine(path, err)
	}
	committed = true
	return nil
}

func (f shadowFS) openAppend(path string) (*os.File, error) {
	rel, err := f.rel(path)
	if err != nil {
		return nil, err
	}
	h, err := f.dir.OpenFile(rel, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, f.confine(path, err)
	}
	st, err := h.Stat()
	if err == nil && st.IsDir() {
		err = &fs.PathError{Op: "open", Path: path, Err: fmt.Errorf("not a regular file: %w", fs.ErrInvalid)}
	}
	if err == nil {
		err = f.soleLink(h, path)
	}
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return h, nil
}

func (f shadowFS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := f.openAppend(path)
	if err != nil {
		return nil, err
	}
	return localfs.AppendHandleOf(h), nil
}

func (f shadowFS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := f.openAppend(path)
	if err != nil {
		return nil, err
	}
	return localfs.LockOpened(ctx, h, path)
}

var shadowTmpSeq atomic.Uint64
