package ports

import (
	"context"
	"time"
)

type PushHTTPRequest struct {
	Endpoint        string
	Authorization   string
	ContentEncoding string
	ContentType     string
	TTL             string
	Urgency         string
	Body            []byte
	Timeout         time.Duration
}

type PushHTTPResponse struct {
	StatusCode int
	Status     string
	Body       string
}

type PushHTTPClient interface {
	ModeMarker
	PostPush(ctx context.Context, req PushHTTPRequest) (PushHTTPResponse, error)
}
