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
	if strings.TrimSpace(r.Key) == "" || r.Timeout <= 0 || r.MaxResponseBytes < 1 || r.MaxResponseBytes > core.MaxResponseCap || len(r.Body) == 0 {
		return core.Response{}, fail(core.CodeInvalidRequest)
	}
	u, ok := officialURL(r.Endpoint)
	if !ok {
		return core.Response{}, fail(core.CodeInvalidRequest)
	}
	w := wire{
		Transport:   core.Transport{Endpoint: r.Endpoint, Key: r.Key, Timeout: r.Timeout, MaxResponseBytes: r.MaxResponseBytes},
		hasMessages: true,
		body:        r.Body,
		lenient:     true,
	}
	return c.bounded(ctx, u, w, func(core.StreamProgress) {})
}
