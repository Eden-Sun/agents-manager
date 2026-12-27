package speech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	CacheDir = "speech-cache"
	CacheTTL = 14 * 24 * time.Hour
)

type Settings struct {
	Enabled bool
	KeyFile string
	Model   string
	Voice   string
	Speed   float64
}

type Keys interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

type Message func(ctx context.Context, id string) (role, content string, found bool, err error)

type Audio struct {
	Bytes     []byte
	Truncated bool
	Cached    bool
}

type SpendRecorder interface {
	RecordUncertain(ctx context.Context, useCase, provider, model string)
}

type Service struct {
	Settings func(ctx context.Context) Settings
	Keys     Keys
	HTTP     ports.APIHTTPPort
	Files    ports.LocalFS
	Message  Message
	Spend    SpendRecorder
	DataDir  string
	Endpoint string
	Now      func() time.Time

	mu   sync.Mutex
	busy map[string]chan struct{}
}

func (s *Service) Speak(ctx context.Context, user bool, id string) (Audio, error) {
	if !user {
		return Audio{}, ErrUserOnly
	}
	cfg := s.Settings(ctx)
	if !cfg.Enabled {
		return Audio{}, ErrDisabled
	}
	role, content, found, err := s.Message(ctx, id)
	switch {
	case err != nil:
		return Audio{}, ErrStorage
	case !found:
		return Audio{}, ErrNotFound
	case role != "assistant":
		return Audio{}, ErrNotAssistant
	}
	text, truncated := Prepare(content)
	if text == "" {
		return Audio{}, ErrNothingToSay
	}
	path := s.path(id, cfg, text)
	release, err := s.lock(ctx, path)
	if err != nil {
		return Audio{}, ErrTimeout
	}
	defer release()
	if raw, err := s.Files.ReadFile(ctx, path, MaxAudioBytes); err == nil && len(raw) > 0 {
		return Audio{Bytes: raw, Truncated: truncated, Cached: true}, nil
	}
	key, err := s.Keys.ReadKey(ctx, cfg.KeyFile)
	if err != nil || strings.TrimSpace(key) == "" {
		return Audio{}, ErrKey
	}
	bg := context.WithoutCancel(ctx)
	audio, mayHaveBilled, err := send(bg, s.HTTP, s.endpoint(), strings.TrimSpace(key), cfg, text)
	if mayHaveBilled && s.Spend != nil {
		s.Spend.RecordUncertain(bg, "voice_output", claudeapi.ProviderOpenAI, cfg.Model)
	}
	if err != nil {
		return Audio{}, err
	}
	slog.Info("speech: OpenAI TTS 產生朗讀", "message_id", id, "chars", len([]rune(text)), "model", cfg.Model, "truncated", truncated)
	s.store(bg, path, audio)
	return Audio{Bytes: audio, Truncated: truncated}, nil
}

func (s *Service) endpoint() string {
	if s.Endpoint != "" {
		return s.Endpoint
	}
	return Endpoint
}

func (s *Service) path(id string, cfg Settings, text string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{id, cfg.Model, cfg.Voice, strconv.FormatFloat(cfg.Speed, 'f', -1, 64), text}, "\x00")))
	return filepath.Join(s.DataDir, CacheDir, hex.EncodeToString(sum[:])+".mp3")
}

func (s *Service) store(ctx context.Context, path string, audio []byte) {
	dir := filepath.Dir(path)
	if err := s.Files.MkdirAll(ctx, dir, 0o700); err != nil {
		slog.Warn("speech: 建不了朗讀快取目錄", "error", err)
		return
	}
	if err := s.Files.WriteFileAtomic(ctx, path, audio, 0o600); err != nil {
		slog.Warn("speech: 寫不進朗讀快取", "error", err)
		return
	}
	s.prune(ctx, dir, path)
}

func (s *Service) prune(ctx context.Context, dir, keep string) {
	entries, err := s.Files.ReadDir(ctx, dir)
	if err != nil {
		return
	}
	cutoff := s.Now().Add(-CacheTTL)
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if path == keep || !strings.HasSuffix(e.Name(), ".mp3") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = s.Files.Remove(ctx, path)
		}
	}
}

func (s *Service) lock(ctx context.Context, key string) (func(), error) {
	for {
		s.mu.Lock()
		if s.busy == nil {
			s.busy = map[string]chan struct{}{}
		}
		held, taken := s.busy[key]
		if !taken {
			done := make(chan struct{})
			s.busy[key] = done
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.busy, key)
				s.mu.Unlock()
				close(done)
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
