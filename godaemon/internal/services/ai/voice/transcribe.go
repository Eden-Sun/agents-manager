package voice

import (
	"context"
)

type Provider string

const (
	ProviderOpenAI Provider = "openai"
	ProviderGemini Provider = "gemini"
)

func (p Provider) Normalized() Provider {
	if p == ProviderGemini {
		return ProviderGemini
	}
	return ProviderOpenAI
}

func (p Provider) Other() Provider {
	if p.Normalized() == ProviderGemini {
		return ProviderOpenAI
	}
	return ProviderGemini
}

type Settings struct {
	Enabled  bool
	KeyFile  string
	Provider Provider
	Backup   bool
	Language Language
}

type Keys interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

type Upload func(ctx context.Context) (id string, audio []byte, durationMs int64, err error)

func KeyedEndpoint(settings func(context.Context) Settings, keys Keys) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		cfg := settings(ctx)
		if !cfg.Enabled {
			return "", "", ErrDisabled
		}
		key, err := keys.ReadKey(ctx, cfg.KeyFile)
		if err != nil {
			return "", "", ErrKey
		}
		return Endpoint, key, nil
	}
}

func GeminiKeyedEndpoint(settings func(context.Context) Settings, keys Keys, url string) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		cfg := settings(ctx)
		if !cfg.Enabled {
			return "", "", ErrDisabled
		}
		key, err := keys.ReadKey(ctx, cfg.KeyFile)
		if err != nil {
			return "", "", ErrKey
		}
		return url, key, nil
	}
}

func (s *Service) Transcribe(ctx context.Context, user bool, botID string, upload Upload) Result {
	if !user {
		return Result{Err: ErrUserOnly}
	}
	if !s.Settings(ctx).Enabled {
		return Result{Err: ErrDisabled}
	}
	release, ok := s.Runtime.TryUpload()
	if !ok {
		return Result{Err: ErrBusy}
	}
	defer release()
	name, label, found, err := s.Store.Subject(ctx, botID)
	if err != nil {
		return Result{Err: ErrStorage}
	}
	if !found {
		return Result{Err: ErrBotNotFound}
	}
	id, audio, durationMs, err := upload(ctx)
	if err != nil {
		return Result{Err: err}
	}
	active, keywords, early := s.Admit(ctx, botID, name, label, id, audio)
	if early != nil {
		return *early
	}
	release()
	done := make(chan Result, 1)
	s.Spawn(context.WithoutCancel(ctx), func(bg context.Context) {
		out := Result{Err: ErrUnconfirmed}
		defer func() { done <- out }()
		out = s.Run(context.WithoutCancel(bg), active, audio, keywords, durationMs)
	})
	select {
	case out := <-done:
		return out
	case <-ctx.Done():
		return Result{Err: ErrUnconfirmed}
	}
}

func GeminiLiveKeyedEndpoint(settings func(context.Context) Settings, keys Keys) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		cfg := settings(ctx)
		if !cfg.Enabled {
			return "", "", ErrDisabled
		}
		key, err := keys.ReadKey(ctx, cfg.KeyFile)
		if err != nil {
			return "", "", ErrKey
		}
		return GeminiLiveEndpointBase, key, nil
	}
}
