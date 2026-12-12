package miscreads

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const dumpOutputLimit = 256 << 20

var (
	errTruncated = errors.New("ps 輸出被截斷")
	localExec    = func() ports.HostExecPort { return hostexec.New(hostexec.Config{Local: localfs.New()}) }
)

type localRuntime struct{ ports.HostRuntime }

func (localRuntime) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	if host != localHost {
		return nil, ports.NewPortError(ports.PortUnavailable, "只讀本機行程表")
	}
	return &ports.HostFence{HostID: localHost}, nil
}

type wholeOutput struct{ ports.HostExecPort }

func (e wholeOutput) Exec(ctx context.Context, fence ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	res, err := e.HostExecPort.Exec(ports.WithExecOutputLimit(ctx, dumpOutputLimit), fence, cmd, stdin)
	if err != nil {
		return res, err
	}
	if res.StdoutTruncated {
		return res, errTruncated
	}
	res.Stdout = utf8lossy.String([]byte(res.Stdout))
	return res, nil
}

type readOnlyBots struct{ conn db.CoreConn }

func (b readOnlyBots) Read(fn func(db.CoreConn) error) error { return fn(b.conn) }

type Mem interface {
	Sample(ctx context.Context) memproc.MemSnapshot
	Processes(ctx context.Context, host string) (memproc.MemProcesses, error)
}

func memSnapshot(rt *Runtime, r *http.Request) (any, error) {
	return rt.Mem.Sample(r.Context()), nil
}

func hostProcesses(rt *Runtime, r *http.Request) (any, error) {
	q, ok := plainQuery(r)
	if !ok {
		return nil, errToRust
	}
	host, given := q["host"]
	if !given {
		host = localHost
	}
	if !rt.Known(r.Context(), host) {
		return nil, &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{
			"error": "not_found", "what": "host", "host": host, "message": "unknown host `" + host + "`",
		}}
	}
	out, err := rt.Mem.Processes(r.Context(), host)
	if err != nil {
		return nil, upstream(err)
	}
	return out, nil
}

func memProcesses(w http.ResponseWriter, r *http.Request) {
	if current.Load() != nil {
		serve(hostProcesses).ServeHTTP(w, r)
		return
	}
	q, ok := plainQuery(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	if host, given := q["host"]; given && host != localHost {
		deps.Proxy(w, r)
		return
	}
	svc := memproc.Service{
		Probe: memproc.NewLivePaneProbe(localRuntime{}, wholeOutput{localExec()}, localfs.New()),
		Bots:  memproc.DBBots{DB: readOnlyBots{deps.DB()}},
	}
	out, err := svc.Processes(r.Context(), localHost)
	if err != nil {
		deps.Proxy(w, r)
		return
	}
	reply(w, r, http.StatusOK, out)
}
