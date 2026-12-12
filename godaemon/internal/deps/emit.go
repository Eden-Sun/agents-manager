package deps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
)

const (
	EmitPath      = "/internal/emit"
	P2GroupsEnv   = "AM_GO_P2_GROUPS"
	defaultEmitTO = time.Second
)

var loopbackHosts = map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true}

type Emitter struct {
	URL    string
	Secret string
	Client *http.Client
	Local  func(ctx context.Context, kind string, payload any) error
}

var configuredEmitter atomic.Pointer[Emitter]

func SetEmitter(e *Emitter) {
	configuredEmitter.Store(e)
}

func CanEmit() bool {
	return configuredEmitter.Load() != nil
}

func NewEmitter(upstream, secret string) (*Emitter, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", upstream, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("upstream %q must be an http(s) URL with a host", upstream)
	}
	if !loopbackHosts[u.Hostname()] {
		return nil, fmt.Errorf("upstream %q must be loopback: the gateway secret never leaves this host", upstream)
	}
	if secret == "" {
		return nil, errors.New("emit requires AM_GATEWAY_SECRET")
	}
	return &Emitter{
		URL:    strings.TrimSuffix(upstream, "/") + EmitPath,
		Secret: secret,
		Client: &http.Client{
			Timeout:       defaultEmitTO,
			Transport:     &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (e *Emitter) Emit(ctx context.Context, kind string, payload any) error {
	if e.Local != nil {
		return e.Local(ctx, kind, payload)
	}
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

func EmitAfterCommit(kind string, payload any) func() {
	e := configuredEmitter.Load()
	return func() {
		if e == nil {
			slog.Warn("WS emit skipped: no emitter configured", "kind", kind)
			return
		}
		if err := e.Emit(context.Background(), kind, payload); err != nil {
			slog.Warn("WS emit failed; the DB commit stands", "kind", kind, "error", err)
		}
	}
}

func P2GroupEnabled(group string) bool {
	group = strings.TrimSpace(group)
	if group == "" {
		return false
	}
	if standalone() {
		return true
	}
	for _, g := range strings.Split(os.Getenv(P2GroupsEnv), ",") {
		if strings.TrimSpace(g) == group {
			return true
		}
	}
	return false
}
