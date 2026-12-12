package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var errShuttingDown = errors.New("關機中，不開新的付費呼叫")

type paidHTTP struct {
	port    ports.APIHTTPPort
	closing <-chan struct{}
}

func (p paidHTTP) PortMode() ports.Mode { return p.port.PortMode() }

func (p paidHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-p.closing:
		return nil, errShuttingDown
	default:
		return p.port.RoundTrip(req)
	}
}

func (c *core) paidHTTPPort() ports.APIHTTPPort {
	return paidHTTP{port: c.outbound.http, closing: c.state.Shutdown()}
}

func (c *core) paidTask(name string, run func(context.Context)) {
	select {
	case <-c.state.Shutdown():
		slog.Warn("關機中，不開始新的付費任務", "task", name)
		return
	default:
	}
	c.state.Background.Go(context.Background(), name, func(ctx context.Context) {
		run(context.WithoutCancel(ctx))
	})
}
