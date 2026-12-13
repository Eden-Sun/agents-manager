package codexreset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	File     = "codex-reset.json"
	LoopName = "codex-reset"
	Every    = 30 * time.Minute

	maxBytes       = 1024 * 1024
	maxRedirects   = 10
	requestTimeout = 20 * time.Second
	userAgent      = "agents-manager/1.0 (+https://github.com/Eden-Sun/agents-manager)"
	newFileMode    = fs.FileMode(0o600)
)

type Deps struct {
	HTTP    ports.APIHTTPPort
	FS      ports.LocalFS
	Clock   ports.Clock
	Emit    func(kind string, payload map[string]any)
	DataDir string
}

type Service struct {
	d      Deps
	path   string
	client *http.Client

	mu    sync.Mutex
	state State
}

type portTransport struct{ port ports.APIHTTPPort }

func (t portTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.port.RoundTrip(req)
}

func New(ctx context.Context, d Deps) (*Service, error) {
	if d.HTTP == nil || d.FS == nil || d.Clock == nil || d.Emit == nil || d.DataDir == "" {
		return nil, errors.New("codexreset needs an HTTP port, a file system, a clock, an emitter and a data directory")
	}
	path := filepath.Join(d.DataDir, File)
	return &Service{
		d: d, path: path, state: load(ctx, d.FS, path),
		client: &http.Client{
			Transport: portTransport{d.HTTP}, Timeout: requestTimeout,
			CheckRedirect: func(_ *http.Request, via []*http.Request) error {
				if len(via) > maxRedirects {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
	}, nil
}

func load(ctx context.Context, files ports.LocalFS, path string) State {
	raw, err := files.ReadFile(ctx, path, 0)
	if err != nil {
		return State{}
	}
	var state State
	if err := serdejson.Unmarshal(raw, &state); err != nil {
		return State{}
	}
	return state
}

func (s *Service) View() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Snapshot == nil {
		return nil
	}
	return s.state.Snapshot.view()
}

func (s *Service) Run(ctx context.Context) {
	for delay := time.Duration(0); ; delay = Every {
		if err := s.d.Clock.Sleep(ctx, delay); err != nil {
			return
		}
		if err := s.tick(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("Codex reset refresh failed; retaining previous announcements", "error", err)
		}
	}
}

func (s *Service) tick(ctx context.Context) error {
	forecast, feed, err := s.fetch(ctx)
	if err != nil {
		return err
	}
	view, err := s.apply(ctx, forecast, feed)
	if err != nil {
		return err
	}
	s.d.Emit(eventbus.KindCodexResetUpdated, view)
	return nil
}

func (s *Service) apply(ctx context.Context, forecast, feed any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := update(s.state, forecast, feed, s.d.Clock.Now())
	if err != nil {
		return nil, err
	}
	raw, err := serdejson.Marshal(next)
	if err != nil {
		return nil, err
	}
	mode := newFileMode
	if st, err := s.d.FS.Stat(ctx, s.path); err == nil {
		mode = st.Mode().Perm()
	}
	if err := s.d.FS.WriteFileAtomic(ctx, s.path, raw, mode); err != nil {
		return nil, err
	}
	s.state = next
	return next.Snapshot.view(), nil
}

func (s *Service) fetch(ctx context.Context) (forecast, feed any, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type reply struct {
		into  *any
		value any
		err   error
	}
	replies := make(chan reply, 2)
	get := func(path string, into *any) {
		var v any
		err := fmt.Errorf("codex reset fetch of %s panicked", path)
		defer func() { replies <- reply{into: into, value: v, err: err} }()
		v, err = s.get(ctx, path)
	}
	go func() {
		defer gosafe.Recover("codexreset.Service.fetch")
		get("api/forecast", &forecast)
	}()
	go func() {
		defer gosafe.Recover("codexreset.Service.fetch")
		get("api/feed", &feed)
	}()
	for range 2 {
		r := <-replies
		if r.err != nil {
			return nil, nil, r.err
		}
		*r.into = r.value
	}
	return forecast, feed, nil
}

func (s *Service) get(ctx context.Context, path string) (any, error) {
	url := Source + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fmt.Errorf("HTTP status %s for url (%s)", resp.Status, url)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBytes {
		return nil, errors.New("reset response exceeds size limit")
	}
	return serdejson.DecodeAny(string(raw))
}
