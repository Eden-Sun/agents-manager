package deps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
)

const (
	EmitPath      = "/internal/emit"
	P2GroupsEnv   = "AM_GO_P2_GROUPS"
	defaultEmitTO = time.Second
)

type Emitter struct {
	URL    string
	Secret string
	Client *http.Client
}

func NewEmitter(upstream, secret string) (*Emitter, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", upstream, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("upstream %q must be an http(s) URL with a host", upstream)
	}
	if secret == "" {
		return nil, errors.New("emit requires AM_GATEWAY_SECRET")
	}
	return &Emitter{
		URL:    strings.TrimSuffix(upstream, "/") + EmitPath,
		Secret: secret,
		Client: &http.Client{Timeout: defaultEmitTO},
	}, nil
}

func (e *Emitter) Emit(ctx context.Context, kind string, payload any) error {
	body, err := json.Marshal(struct {
		Kind    string `json:"kind"`
		Payload any    `json:"payload"`
	}{Kind: kind, Payload: payload})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(access.GatewaySecretHeader, e.Secret)
	resp, err := e.Client.Do(req)
	if err != nil {
		return fmt.Errorf("emit %s: %w", kind, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("emit %s: status %d", kind, resp.StatusCode)
	}
	return nil
}

func P2GroupEnabled(group string) bool {
	for _, g := range strings.Split(os.Getenv(P2GroupsEnv), ",") {
		if strings.TrimSpace(g) == group {
			return true
		}
	}
	return false
}
