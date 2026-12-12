package extaccess

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpsrv"
)

type trackedListener struct {
	net.Listener
	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func (t *trackedListener) Accept() (net.Conn, error) {
	c, err := t.Listener.Accept()
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	t.conns[c] = struct{}{}
	return &trackedConn{Conn: c, owner: t}, nil
}

func (t *trackedListener) shut() {
	t.mu.Lock()
	t.closed = true
	conns := t.conns
	t.conns = map[net.Conn]struct{}{}
	t.mu.Unlock()
	_ = t.Listener.Close()
	for c := range conns {
		_ = c.Close()
	}
}

type trackedConn struct {
	net.Conn
	owner *trackedListener
	once  sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.owner.mu.Lock()
		delete(c.owner.conns, c.Conn)
		c.owner.mu.Unlock()
	})
	return c.Conn.Close()
}

func serve(ctx context.Context, l net.Listener, h http.Handler, done chan struct{}) {
	defer close(done)
	tl := &trackedListener{Listener: l, conns: map[net.Conn]struct{}{}}
	stop := context.AfterFunc(ctx, tl.shut)
	defer stop()
	srv := httpsrv.New(h)
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	if err := srv.Serve(tl); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
		slog.Warn("external listener stopped", "error", err.Error())
	}
	tl.shut()
}

type leaseKey struct{}

func denied(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "external_access_disabled"})
}

func (a *Access) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !access.IsExternal(r) {
			next.ServeHTTP(w, r)
			return
		}
		ep := a.currentEpoch()
		if ep == nil {
			denied(w)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(ep.ctx, cancel)
		defer func() {
			stop()
			cancel()
		}()
		gw := &guardWriter{ResponseWriter: w, epoch: ep.ctx}
		next.ServeHTTP(gw, r.WithContext(context.WithValue(ctx, leaseKey{}, ep.ctx.Done())))
		if !gw.wrote && ep.ctx.Err() != nil {
			gw.deny()
		}
	})
}

func (a *Access) Lease(r *http.Request) <-chan struct{} {
	lease, _ := r.Context().Value(leaseKey{}).(<-chan struct{})
	return lease
}

var errDisconnected = errors.New("external access disabled")

type guardWriter struct {
	http.ResponseWriter
	epoch  context.Context
	wrote  bool
	denied bool
}

func (g *guardWriter) deny() {
	if g.wrote {
		return
	}
	g.wrote, g.denied = true, true
	denied(g.ResponseWriter)
}

func (g *guardWriter) WriteHeader(code int) {
	if g.wrote {
		return
	}
	if g.epoch.Err() != nil {
		g.deny()
		return
	}
	g.wrote = true
	g.ResponseWriter.WriteHeader(code)
}

func (g *guardWriter) Write(b []byte) (int, error) {
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	if g.denied || g.epoch.Err() != nil {
		return 0, errDisconnected
	}
	return g.ResponseWriter.Write(b)
}

func (g *guardWriter) Flush() {
	if g.epoch.Err() != nil {
		return
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *guardWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }
