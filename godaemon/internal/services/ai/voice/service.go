package voice

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

type Store interface {
	Insert(ctx context.Context, id string, fp Fingerprint) (bool, error)
	Complete(ctx context.Context, id string, fp Fingerprint) (int64, error)
	Lookup(ctx context.Context, id string) (fp []byte, completed bool, found bool, err error)
	Subject(ctx context.Context, botID string) (name, label string, found bool, err error)
}

type Service struct {
	Runtime        *Runtime
	Store          Store
	HTTP           ports.APIHTTPPort
	Validate       func([]byte) (AudioFormat, error)
	Endpoint       func(ctx context.Context) (url, key string, err error)
	GeminiEndpoint func(ctx context.Context) (url, key string, err error)
	LiveEndpoint   func(ctx context.Context) (url, key string, err error)
	LiveDial       func(ctx context.Context, url, key string) (LiveConn, error)
	Settings       func(ctx context.Context) Settings
	Spawn          func(ctx context.Context, run func(context.Context))
	Shutdown       <-chan struct{}
	Spend          SpendRecorder
	Hosts          func(context.Context) []string
}

func (s *Service) Keywords(ctx context.Context, bot, project string) []string {
	if s.Hosts == nil {
		return Keywords(bot, project)
	}
	return Keywords(bot, project, s.Hosts(ctx)...)
}

type SpendRecorder interface {
	Record(ctx context.Context, useCase, model string, usage *claudeapi.Usage)
	RecordProvider(ctx context.Context, useCase, provider, model string, usage *claudeapi.Usage)
	RecordUncertain(ctx context.Context, useCase, provider, model string)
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

type attemptFailure struct {
	err      error
	eligible bool
}

func fallbackEligible(err error, status int) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoCredits) || errors.Is(err, ErrRateLimited) || errors.Is(err, ErrTimeout) {
		return true
	}
	if errors.Is(err, ErrKey) || errors.Is(err, ErrDisabled) || errors.Is(err, ErrUnconfirmed) {
		return true
	}
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return true
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	return status == 0
}

var totalAttemptsBudget = 80 * time.Second

func asVoiceError(err error) Error {
	var ve Error
	if errors.As(err, &ve) {
		return ve
	}
	return ErrUpstream
}

func (s *Service) Run(ctx context.Context, a *Active, audio []byte, keywords []string, durationMs int64) Result {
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
	if totalAttemptsBudget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, totalAttemptsBudget)
		defer cancel()
	}
	settings := Settings{}
	if s.Settings != nil {
		settings = s.Settings(ctx)
	}
	primary := settings.Provider.Normalized()
	order := []Provider{primary}
	if settings.Backup {
		other := primary.Other()
		if s.resolver(other) != nil {
			order = append(order, other)
		}
	}
	inserted := false
	ensureInserted := func() (Result, bool) {
		if inserted {
			return Result{}, true
		}
		ins, err := s.Store.Insert(ctx, a.ID, a.Fingerprint)
		if err != nil {
			return Result{Err: ErrStorage}, false
		}
		if !ins {
			saved, err := StoredAdmission(ctx, s.Store, a.ID, a.Fingerprint)
			if err != nil {
				return Result{Err: err}, false
			}
			if saved == nil {
				saved = ErrStorage
			}
			if r, ok := a.CachedFor(); ok {
				return r, false
			}
			return Result{Err: saved}, false
		}
		inserted = true
		return Result{}, true
	}
	var failures []attemptFailure
	finish := func(final error) Result {
		return Result{Err: final}
	}
	for i, provider := range order {
		if closed(s.Shutdown) {
			if inserted {
				return Result{Err: ErrUnconfirmed}
			}
			if len(failures) == 0 {
				return Result{Err: ErrDisabled}
			}
			break
		}
		resolver := s.resolver(provider)
		if resolver == nil {
			continue
		}
		url, key, rerr := resolver(ctx)
		last := i == len(order)-1
		if rerr != nil {
			failures = append(failures, attemptFailure{err: rerr, eligible: fallbackEligible(rerr, 0)})
			if !failures[len(failures)-1].eligible && !last {
				return finish(rerr)
			}
			continue
		}
		var send func() sendOutcome
		geminiRecorded := false
		if provider == ProviderGemini {
			geminiData, mime, gerr := geminiAudio(format, audio)
			if gerr != nil {
				eligible := asVoiceError(gerr).Code == FromAudio(AudioUnsupported).Code
				failures = append(failures, attemptFailure{err: gerr, eligible: eligible})
				if !eligible && !last {
					return finish(gerr)
				}
				continue
			}
			greq, gerr := newGeminiRequest(url, key, geminiData, mime, keywords, settings.Language)
			if gerr != nil {
				failures = append(failures, attemptFailure{err: gerr})
				if !last {
					return finish(gerr)
				}
				continue
			}
			if s.Spend != nil {
				spend := s.Spend
				greq.Record = func(model string, usage *claudeapi.Usage) {
					geminiRecorded = true
					spend.Record(context.WithoutCancel(ctx), "voice_input", model, usage)
				}
			}
			send = func() sendOutcome { return greq.send(ctx, s.HTTP) }
		} else {
			up, uerr := NewUpstreamRequest(url, key, audio, format, keywords, settings.Language)
			if uerr != nil {
				failures = append(failures, attemptFailure{err: uerr})
				if !last {
					return finish(uerr)
				}
				continue
			}
			send = func() sendOutcome { return up.send(ctx, s.HTTP) }
		}
		if early, ok := ensureInserted(); !ok {
			return early
		}
		if closed(s.Shutdown) {
			return Result{Err: ErrUnconfirmed}
		}
		out := send()
		if provider == ProviderOpenAI {
			s.recordOpenAI(context.WithoutCancel(ctx), out, durationMs)
		} else if !geminiRecorded && s.Spend != nil && (errors.Is(out.err, ErrTimeout) || errors.Is(out.err, ErrUnconfirmed)) {
			s.Spend.RecordUncertain(context.WithoutCancel(ctx), "voice_input", claudeapi.ProviderGemini, GeminiVoiceModel)
		}
		if out.err == nil {
			var outcome Result
			if n, cerr := s.Store.Complete(ctx, a.ID, a.Fingerprint); cerr == nil && n == 1 {
				usedModel := Model
				if provider == ProviderGemini {
					usedModel = GeminiVoiceModel
				}
				outcome = Result{Transcript: Transcript{RequestID: a.ID, Text: out.text, Model: usedModel}}
			} else {
				outcome = Result{Err: ErrStorage}
			}
			a.Cache(outcome, s.Shutdown)
			return outcome
		}
		failure := attemptFailure{err: out.err, eligible: fallbackEligible(out.err, out.status)}
		failures = append(failures, failure)
		if !failure.eligible || last {
			break
		}
	}
	if len(failures) == 0 {
		return Result{Err: ErrDisabled}
	}
	final := failures[0].err
	if len(failures) >= 2 {
		final = BothFailed(asVoiceError(failures[0].err), asVoiceError(failures[1].err))
	}
	outcome := Result{Err: final}
	if inserted {
		a.Cache(outcome, s.Shutdown)
	}
	return outcome
}

func (s *Service) recordOpenAI(ctx context.Context, out sendOutcome, durationMs int64) {
	if s.Spend == nil {
		return
	}
	if out.billed {
		seconds := out.seconds
		if seconds == nil {
			seconds = clientDurationSeconds(durationMs)
		}
		if seconds != nil {
			s.Spend.RecordProvider(ctx, "voice_input", claudeapi.ProviderOpenAI, Model, &claudeapi.Usage{AudioSeconds: seconds})
			return
		}
		s.Spend.RecordUncertain(ctx, "voice_input", claudeapi.ProviderOpenAI, Model)
		return
	}
	if errors.Is(out.err, ErrTimeout) || errors.Is(out.err, ErrUnconfirmed) {
		s.Spend.RecordUncertain(ctx, "voice_input", claudeapi.ProviderOpenAI, Model)
	}
}

const clientDurationSlackSeconds = 5

func clientDurationSeconds(durationMs int64) *float64 {
	if durationMs <= 0 || durationMs > (MaxAudioSeconds+clientDurationSlackSeconds)*1000 {
		return nil
	}
	seconds := min(float64(durationMs)/1000, MaxAudioSeconds)
	return &seconds
}

func (s *Service) resolver(provider Provider) func(context.Context) (string, string, error) {
	if provider == ProviderGemini {
		return s.GeminiEndpoint
	}
	return s.Endpoint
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
	return a, s.Keywords(ctx, botName, projectLabel), nil
}
