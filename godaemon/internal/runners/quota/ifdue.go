package quota

import (
	"context"
	"errors"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const GrokRetryAfterFailure = 15 * time.Minute

var ErrGrokNotLoggedIn = errors.New("grok is not logged in")

type GrokDeps interface {
	GrokDisabled(ctx context.Context, host string) bool
	ToolsDetected(ctx context.Context, host string) bool
	DetectTools(ctx context.Context, host string) error
	GrokLoggedIn(ctx context.Context, host string) *bool
	CoolingDown(key string) bool
	Park(key string, d time.Duration)
	RefreshGrok(ctx context.Context, host string) (bool, error)
	MarkGrokLoggedOut(ctx context.Context, host string)
}

func RefreshGrokIfDue(ctx context.Context, d GrokDeps, host string) (*bool, error) {
	if d.GrokDisabled(ctx, host) {
		return nil, nil
	}
	key := qm.QuotaKey(host, "grok")
	if !d.ToolsDetected(ctx, host) {
		if err := d.DetectTools(ctx, host); err != nil {
			return nil, err
		}
	}
	if !ShouldProbeGrok(d.GrokLoggedIn(ctx, host), d.CoolingDown(key)) {
		return nil, nil
	}
	v, err := d.RefreshGrok(ctx, host)
	if err == nil {
		return &v, nil
	}
	if errors.Is(err, ErrGrokNotLoggedIn) {
		d.MarkGrokLoggedOut(ctx, host)
		return nil, nil
	}
	d.Park(key, GrokRetryAfterFailure)
	return nil, err
}

type AgyFailure struct {
	Err        error
	Superseded bool
}

func (f *AgyFailure) Error() string { return f.Err.Error() }
func (f *AgyFailure) Unwrap() error { return f.Err }

type AgyDeps[F any] interface {
	AgyState(ctx context.Context, host string) (installed bool, loggedIn *bool, ok bool)
	Fence(ctx context.Context, host string) (F, bool)
	BackoffActive(key string, fence F) bool
	RefreshAgyFenced(ctx context.Context, host string) (*F, bool, *AgyFailure)
	ClearBackoff(ctx context.Context, host string, fence F)
	NoteFailure(ctx context.Context, host string, fence F)
}

func RefreshAgyIfDue[F any](ctx context.Context, d AgyDeps[F], host string) (*bool, error) {
	if installed, loggedIn, ok := d.AgyState(ctx, host); ok && installed && loggedIn != nil && !*loggedIn {
		return nil, nil
	}
	return RefreshAgyGated[F](ctx, d, host)
}

func RefreshAgyGated[F any](ctx context.Context, d AgyDeps[F], host string) (*bool, error) {
	key := qm.QuotaKey(host, "agy")
	cur, ok := d.Fence(ctx, host)
	if !ok {
		return nil, nil
	}
	if d.BackoffActive(key, cur) {
		return nil, nil
	}
	fence, v, fail := d.RefreshAgyFenced(ctx, host)
	if fail == nil {
		if fence != nil {
			d.ClearBackoff(ctx, host, *fence)
		}
		return &v, nil
	}
	if fence != nil && AgyStartsBackoff(fail.Superseded) {
		d.NoteFailure(ctx, host, *fence)
	}
	return nil, fail.Err
}
