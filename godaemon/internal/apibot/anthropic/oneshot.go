package anthropic

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type OneShotRequest struct {
	Endpoint         string
	Key              string
	Timeout          time.Duration
	MaxResponseBytes int
	Body             []byte
}

func (c Client) OneShot(ctx context.Context, r OneShotRequest) (core.Response, error) {
	response, _, err := c.OneShotWithUsage(ctx, r)
	return response, err
}

func (c Client) OneShotWithUsage(ctx context.Context, r OneShotRequest) (core.Response, any, error) {
	if strings.TrimSpace(r.Key) == "" || r.Timeout <= 0 || r.MaxResponseBytes < 1 || r.MaxResponseBytes > core.MaxResponseCap || len(r.Body) == 0 {
		return core.Response{}, nil, fail(core.CodeInvalidRequest)
	}
	u, ok := officialURL(r.Endpoint)
	if !ok {
		return core.Response{}, nil, fail(core.CodeInvalidRequest)
	}
	var failed any
	w := wire{
		Transport:   core.Transport{Endpoint: r.Endpoint, Key: r.Key, Timeout: r.Timeout, MaxResponseBytes: r.MaxResponseBytes},
		hasMessages: true,
		body:        r.Body,
		lenient:     true,
		failedUsage: &failed,
	}
	response, err := c.bounded(ctx, u, w, func(core.StreamProgress) {})
	if err == nil {
		failed = nil
	}
	return response, failed, err
}
