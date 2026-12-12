package voice

import (
	"bytes"
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Store interface {
	Insert(ctx context.Context, id string, fp Fingerprint) (bool, error)
	Complete(ctx context.Context, id string, fp Fingerprint) (int64, error)
	Lookup(ctx context.Context, id string) (fp []byte, completed bool, found bool, err error)
	Subject(ctx context.Context, botID string) (name, label string, found bool, err error)
}

type Service struct {
	Runtime  *Runtime
	Store    Store
	HTTP     ports.APIHTTPPort
	Validate func([]byte) (AudioFormat, error)
	Endpoint func(ctx context.Context) (url, key string, err error)
	Settings func(ctx context.Context) Settings
	Spawn    func(ctx context.Context, run func(context.Context))
	Shutdown <-chan struct{}
}

func closed(c <-chan struct{}) bool {
	if c == nil {
		return false
	}
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func StoredAdmission(ctx context.Context, s Store, id string, fp Fingerprint) (error, error) {
	saved, completed, found, err := s.Lookup(ctx, id)
	if err != nil {
		return nil, ErrStorage
	}
	if !found {
		return nil, nil
	}
	switch {
	case !bytes.Equal(saved, fp[:]):
		return ErrIDConflict, nil
	case completed:
		return ErrExpired, nil
	default:
		return ErrUnconfirmed, nil
	}
}

func (s *Service) Run(ctx context.Context, a *Active, audio []byte, keywords []string) Result {
	defer a.Release()
	format, err := s.Validate(audio)
	if err != nil {
		var ae AudioError
		if errors.As(err, &ae) {
			return Result{Err: FromAudio(ae)}
		}
		var ve Error
		if errors.As(err, &ve) {
			return Result{Err: ve}
		}
		return Result{Err: FromAudio(AudioInvalid)}
	}
	url, key, err := s.Endpoint(ctx)
	if err != nil {
		return Result{Err: err}
	}
	up, err := NewUpstreamRequest(url, key, audio, format, keywords)
	if err != nil {
		return Result{Err: err}
	}
	if closed(s.Shutdown) {
		return Result{Err: ErrDisabled}
	}
	inserted, err := s.Store.Insert(ctx, a.ID, a.Fingerprint)
	if err != nil {
		return Result{Err: ErrStorage}
	}
	if !inserted {
		saved, err := StoredAdmission(ctx, s.Store, a.ID, a.Fingerprint)
		if err != nil {
			return Result{Err: err}
		}
		if saved == nil {
			saved = ErrStorage
		}
		if r, ok := a.CachedFor(); ok {
			return r
		}
		return Result{Err: saved}
	}
	if closed(s.Shutdown) {
		return Result{Err: ErrUnconfirmed}
	}
	var outcome Result
	text, err := up.Send(ctx, s.HTTP)
	if err != nil {
		outcome = Result{Err: err}
	} else if n, err := s.Store.Complete(ctx, a.ID, a.Fingerprint); err == nil && n == 1 {
		outcome = Result{Transcript: Transcript{RequestID: a.ID, Text: text}}
	} else {
		outcome = Result{Err: ErrStorage}
	}
	a.Cache(outcome, s.Shutdown)
	return outcome
}

func (s *Service) Admit(ctx context.Context, botID, botName, projectLabel, id string, audio []byte) (*Active, []string, *Result) {
	fp := ComputeFingerprint(botID, audio)
	if r, ok := s.Runtime.Replay(id, fp); ok {
		return nil, nil, &r
	}
	saved, err := StoredAdmission(ctx, s.Store, id, fp)
	if err != nil {
		return nil, nil, &Result{Err: err}
	}
	if saved != nil {
		if r, ok := s.Runtime.Replay(id, fp); ok {
			return nil, nil, &r
		}
		return nil, nil, &Result{Err: saved}
	}
	a, err := s.Runtime.Acquire(id, fp)
	if err != nil {
		return nil, nil, &Result{Err: err}
	}
	return a, Keywords(botName, projectLabel), nil
}
