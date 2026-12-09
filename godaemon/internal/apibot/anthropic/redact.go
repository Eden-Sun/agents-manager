package anthropic

import (
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func (c Client) String() string {
	return fmt.Sprintf("Client { http: %t, clock: %t }", c.HTTP != nil, c.Clock != nil)
}

func (c Client) GoString() string { return "anthropic." + c.String() }

func (c Client) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (r MessagesRequest) String() string {
	return fmt.Sprintf("MessagesRequest { transport: %s, options: %s, messages: %d }", r.Transport, r.Options, len(r.Messages))
}

func (r MessagesRequest) GoString() string { return "anthropic." + r.String() }

func (r MessagesRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (c ModelsClient) String() string { return fmt.Sprintf("ModelsClient { http: %t }", c.HTTP != nil) }

func (c ModelsClient) GoString() string { return "anthropic." + c.String() }

func (c ModelsClient) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (r OneShotRequest) String() string {
	return fmt.Sprintf("OneShotRequest { endpoint: %s, key: <redacted>, timeout: %s, max_response_bytes: %d, body_len: %d }",
		core.RustStrDebug(core.EndpointOrigin(r.Endpoint)), r.Timeout, r.MaxResponseBytes, len(r.Body))
}

func (r OneShotRequest) GoString() string { return "anthropic." + r.String() }

func (r OneShotRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (a StreamAssembler) String() string {
	return fmt.Sprintf("StreamAssembler { buffered: %d, blocks: %d, stopped: %t }", len(a.buf), len(a.blocks), a.stopped)
}

func (a StreamAssembler) GoString() string { return "anthropic." + a.String() }

func (a StreamAssembler) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (e StreamError) String() string {
	return fmt.Sprintf("StreamError { api: %t, kind: %s, message_len: %d }", e.API, core.SafeLabel(e.Kind), len(e.Message))
}

func (e StreamError) GoString() string { return "anthropic." + e.String() }

func (e StreamError) LogValue() slog.Value { return slog.StringValue(e.String()) }
