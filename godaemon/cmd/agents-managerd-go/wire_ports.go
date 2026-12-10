package main

import (
	"context"
	"database/sql"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

var pendingPorts = map[string]string{
	"ConfigReader":       "W6",
	"EventSink":          "W8",
	"TurnEvents":         "W8",
	"HostRuntime":        "W6",
	"RunPaneReader":      "W6",
	"StyledPaneReader":   "W6",
	"Transcripts":        "W1C",
	"PaneProbe":          "W6",
	"KindProbe":          "W6",
	"CaptureParser":      "W1A",
	"QuotaAccess":        "W2",
	"SystemMessages":     "W1D",
	"Maintenance":        "W3",
	"TurnClose":          "W1B",
	"TurnControl":        "W1B",
	"SupervisorTurnOps":  "W3",
	"SupervisorQuotaOps": "W3",
	"JudgeOps":           "W3",
	"HostProbes":         "W3",
	"LocalAccountView":   "W3",
	"IncidentState":      "W3",
	"BotLamp":            "W3",
	"ControllerRuntime":  "W3",
	"CandidateSwitch":    "W3",
	"DaemonConnection":   "W6",
	"ConfigProjection":   "W6",
}

func newRuntimeSet(c *core) ports.RuntimeSet {
	return ports.RuntimeSet{
		Mode:        ports.ModeReplay,
		DBContext:   shadowDB{conn: c.conn},
		Clock:       shadowClock{Clock: apibotcore.NewLiveClock()},
		BotLock:     shadowBotLock{BotLock: c.state.BotLocks},
		BgTasks:     shadowBgTasks{BgTasks: c.state.Background},
		HerdrPort:   shadow.NewReplayHerdr(nil, nil),
		JudgeLLM:    shadow.NewReplayLLM(),
		HostExec:    c.deny,
		ProcEnv:     c.deny,
		LocalFS:     shadowFS{FS: localfs.New(), root: c.shadowRoot, deny: c.deny},
		RuntimeMeta: runtimeMeta{c: c},
	}
}

type shadowDB struct{ conn *sql.DB }

func (shadowDB) PortMode() ports.Mode { return ports.ModeReplay }
func (d shadowDB) DB() *sql.DB        { return d.conn }
func (d shadowDB) IsShadow() bool     { return db.IsShadow(d.conn) }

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
func (runtimeMeta) Isolated() bool              { return true }
func (m runtimeMeta) Shutdown() <-chan struct{} { return m.c.state.Shutdown() }

type denyPort struct{ calls atomic.Int64 }

func (d *denyPort) refuse(what string) error {
	d.calls.Add(1)
	return ports.NewPortError(ports.PortUnavailable, "shadow 模式不對外："+what)
}

func (d *denyPort) Calls() int64 { return d.calls.Load() }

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
	root string
	deny *denyPort
}

func (shadowFS) PortMode() ports.Mode { return ports.ModeReplay }

func (f shadowFS) guard(path string) error {
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) && (clean == f.root || strings.HasPrefix(clean, f.root+string(filepath.Separator))) {
		return nil
	}
	return f.deny.refuse("寫入 shadow 目錄外的 " + path)
}

func (f shadowFS) Chmod(ctx context.Context, path string, mode fs.FileMode) error {
	if err := f.guard(path); err != nil {
		return err
	}
	return f.FS.Chmod(ctx, path, mode)
}

func (f shadowFS) MkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if err := f.guard(path); err != nil {
		return err
	}
	return f.FS.MkdirAll(ctx, path, perm)
}

func (f shadowFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := f.guard(oldPath); err != nil {
		return err
	}
	if err := f.guard(newPath); err != nil {
		return err
	}
	return f.FS.Rename(ctx, oldPath, newPath)
}

func (f shadowFS) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	if err := f.guard(path); err != nil {
		return err
	}
	return f.FS.WriteFileAtomic(ctx, path, data, mode)
}

func (f shadowFS) Remove(ctx context.Context, path string) error {
	if err := f.guard(path); err != nil {
		return err
	}
	return f.FS.Remove(ctx, path)
}

func (f shadowFS) OpenAppendPrivate(ctx context.Context, path string) (ports.AppendHandle, error) {
	if err := f.guard(path); err != nil {
		return nil, err
	}
	return f.FS.OpenAppendPrivate(ctx, path)
}

func (f shadowFS) LockExclusive(ctx context.Context, path string) (io.Closer, error) {
	if err := f.guard(path); err != nil {
		return nil, err
	}
	return f.FS.LockExclusive(ctx, path)
}
