package claudeapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type Messages interface {
	Send(ctx context.Context, r Request) (Outcome, *Usage, *Error)
}

type Outcome struct {
	Text       string
	Model      string
	StopReason string
	Usage      *Usage
}

func (o Outcome) String() string {
	return fmt.Sprintf("claudeapi.Outcome(text: <len=%d>, model: %s, stop_reason: %s)", len(o.Text), o.Model, o.StopReason)
}

type Client struct {
	API anthropic.Client
}

func (c Client) Send(ctx context.Context, r Request) (Outcome, *Usage, *Error) {
	body, err := r.Body()
	if err != nil {
		return Outcome{}, nil, &Error{Kind: KindBadConfig, Detail: "request could not be encoded"}
	}
	resp, failed, err := c.API.OneShotWithUsage(ctx, anthropic.OneShotRequest{
		Endpoint:         r.Endpoint,
		Key:              r.Key,
		Timeout:          r.Timeout,
		MaxResponseBytes: core.MaxResponseCap,
		Body:             body,
	})
	if err != nil {
		return Outcome{}, ParseUsage(failed), fromAPI(err)
	}
	return Outcome{Text: messageText(resp.Content), Model: resp.Model, StopReason: resp.StopReason, Usage: ParseUsage(resp.Usage)}, nil, nil
}

func (c Client) Complete(ctx context.Context, r Request) (Reply, *Error) {
	out, _, err := c.Send(ctx, r)
	if err != nil {
		return Reply{}, err
	}
	return usable(out, r.Model)
}

func usable(o Outcome, requested string) (Reply, *Error) {
	if o.StopReason == "refusal" {
		return Reply{}, &Error{Kind: KindBadResponse, Detail: "refusal"}
	}
	if strings.TrimSpace(o.Text) == "" {
		stop := o.StopReason
		if stop == "" {
			stop = "none"
		}
		return Reply{}, &Error{Kind: KindBadResponse, Detail: fmt.Sprintf("empty text (stop_reason %s)", stop)}
	}
	model := o.Model
	if model == "" {
		model = requested
	}
	return Reply{Text: o.Text, Model: model, StopReason: o.StopReason, Usage: o.Usage}, nil
}
