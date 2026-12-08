package portstest

import (
	"context"
	"slices"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FakePushHTTPClient struct {
	mu      sync.Mutex
	log     *CallLog
	reqs    []ports.PushHTTPRequest
	replies []pushReply
	handler func(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error)
}

type pushReply struct {
	resp ports.PushHTTPResponse
	err  error
}

var _ ports.PushHTTPClient = (*FakePushHTTPClient)(nil)

func NewFakePushHTTPClient(log *CallLog) *FakePushHTTPClient {
	return &FakePushHTTPClient{log: log}
}

func (c *FakePushHTTPClient) PortMode() ports.Mode { return ports.ModeReplay }

func (c *FakePushHTTPClient) Enqueue(resp ports.PushHTTPResponse, err error) {
	c.mu.Lock()
	c.replies = append(c.replies, pushReply{resp: resp, err: err})
	c.mu.Unlock()
}

func (c *FakePushHTTPClient) SetHandler(fn func(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error)) {
	c.mu.Lock()
	c.handler = fn
	c.mu.Unlock()
}

func (c *FakePushHTTPClient) Requests() []ports.PushHTTPRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ports.PushHTTPRequest, len(c.reqs))
	for i, r := range c.reqs {
		cp := r
		cp.Body = slices.Clone(r.Body)
		out[i] = cp
	}
	return out
}

func (c *FakePushHTTPClient) Reset() {
	c.mu.Lock()
	c.reqs = nil
	c.replies = nil
	c.mu.Unlock()
}

func (c *FakePushHTTPClient) PostPush(ctx context.Context, req ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.PushHTTPResponse{}, err
	}
	cp := req
	cp.Body = slices.Clone(req.Body)
	c.mu.Lock()
	c.reqs = append(c.reqs, cp)
	if c.log != nil {
		c.log.Record("PushHTTPClient", "PostPush", map[string]any{"endpoint": req.Endpoint})
	}
	if len(c.replies) > 0 {
		r := c.replies[0]
		c.replies = c.replies[1:]
		c.mu.Unlock()
		return r.resp, r.err
	}
	fn := c.handler
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, cp)
	}
	return ports.PushHTTPResponse{StatusCode: 201, Status: "201 Created"}, nil
}
