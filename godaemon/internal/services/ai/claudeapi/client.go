package claudeapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type Client struct {
	API anthropic.Client
}

func (c Client) Complete(ctx context.Context, r Request) (Reply, *Error) {
	body, err := r.Body()
	if err != nil {
		return Reply{}, &Error{Kind: KindBadConfig, Detail: "request could not be encoded"}
	}
	resp, err := c.API.OneShot(ctx, anthropic.OneShotRequest{
		Endpoint:         r.Endpoint,
		Key:              r.Key,
		Timeout:          r.Timeout,
		MaxResponseBytes: core.MaxResponseCap,
		Body:             body,
	})
	if err != nil {
		return Reply{}, fromAPI(err)
	}
	if resp.StopReason == "refusal" {
		return Reply{}, &Error{Kind: KindBadResponse, Detail: "refusal"}
	}
	text := messageText(resp.Content)
	if strings.TrimSpace(text) == "" {
		stop := resp.StopReason
		if stop == "" {
			stop = "none"
		}
		return Reply{}, &Error{Kind: KindBadResponse, Detail: fmt.Sprintf("empty text (stop_reason %s)", stop)}
	}
	model := resp.Model
	if model == "" {
		model = r.Model
	}
	return Reply{Text: text, Model: model, StopReason: resp.StopReason, Usage: ParseUsage(resp.Usage)}, nil
}
