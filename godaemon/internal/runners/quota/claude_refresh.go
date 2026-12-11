package quota

import (
	"context"
	"errors"
	"fmt"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type ClaudeProbeEvidence struct {
	CliSaysLoggedOut bool
}

type ClaudeTarget struct {
	Key       string
	Account   *string
	Env       map[string]string
	Names     []string
	LoginOnly bool
	Evidence  ClaudeProbeEvidence
}

type ClaudeProbeOutcome struct {
	LoggedIn       *bool
	Email          *string
	Plan           *string
	Quota          *qm.Quota
	LoginExpiresAt *time.Time
}

var (
	ErrClaudeUnknownAccount = errors.New("unknown claude account")
	ErrClaudeNotInstalled   = errors.New("claude is not installed")
)

type ClaudeForceProbeError struct{ Msg string }

func (e *ClaudeForceProbeError) Error() string { return e.Msg }

type ClaudeRefreshDeps[F any] interface {
	LockProbe(host string) func()
	Fence(ctx context.Context, host string) (F, bool)
	IsCurrent(ctx context.Context, fence F) bool
	HomeForFence(ctx context.Context, fence F) (string, error)
	PlanTargets(ctx context.Context, host, home string, fence F) ([]ClaudeTarget, error)
	ForcedTargets(ctx context.Context, host, home string) []ClaudeTarget
	LoginKnown(ctx context.Context, host string, names []string) bool
	UsageFresh(full string) bool
	ProbeAccount(ctx context.Context, host, home string, t ClaudeTarget, withUsage bool, fence F) (*ClaudeProbeOutcome, error)
	RecordProbeIdentity(ctx context.Context, host, name string, o *ClaudeProbeOutcome, fence F) bool
	Park(full string, loggedOut bool)
	Unpark(full string)
	MarkUsageSeen(full string)
	EmitHostChanged(ctx context.Context, fence F)
	RefreshLoginExpiryOnProbe(ctx context.Context, host string)
	StoredQuota(full string) (*qm.Quota, bool)
}

func SkipUsageProbe(loginKnown, usageFresh bool) bool {
	return loginKnown && usageFresh
}

func superseded(host, what string) error {
	return fmt.Errorf("host `%s` was superseded %s", host, what)
}

func RefreshClaude[F any](ctx context.Context, d ClaudeRefreshDeps[F], host string) (bool, error) {
	unlock := d.LockProbe(host)
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return false, fmt.Errorf("unknown host `%s`", host)
	}
	home, err := d.HomeForFence(ctx, fence)
	if err != nil {
		return false, err
	}
	targets, err := d.PlanTargets(ctx, host, home, fence)
	if err != nil {
		return false, err
	}
	if !d.IsCurrent(ctx, fence) {
		return false, superseded(host, "while preparing the Claude quota probe")
	}
	any, sawMissing, touched, probeSucceeded := false, false, false, false
	for _, t := range targets {
		if !d.IsCurrent(ctx, fence) {
			return false, superseded(host, "during the Claude quota refresh")
		}
		full := qm.QuotaKey(host, t.Key)
		loginKnown := d.LoginKnown(ctx, host, t.Names)
		if t.LoginOnly && loginKnown {
			continue
		}
		if SkipUsageProbe(loginKnown, d.UsageFresh(full)) {
			any = true
			continue
		}
		o, perr := d.ProbeAccount(ctx, host, home, t, !t.LoginOnly, fence)
		if !d.IsCurrent(ctx, fence) {
			return false, superseded(host, "before the Claude quota result could be applied")
		}
		switch {
		case perr != nil:
			d.Park(full, t.Evidence.CliSaysLoggedOut)
		case o == nil:
			sawMissing = true
		default:
			for _, name := range t.Names {
				if d.RecordProbeIdentity(ctx, host, name, o, fence) {
					touched = true
				}
			}
			if !d.IsCurrent(ctx, fence) {
				return false, superseded(host, "while recording Claude identity state")
			}
			switch {
			case t.LoginOnly:
				if o.LoggedIn != nil {
					d.Unpark(full)
					if *o.LoggedIn {
						probeSucceeded = true
					}
				} else {
					d.Park(full, false)
				}
			case o.Quota != nil:
				any = true
				probeSucceeded = true
				d.Unpark(full)
				d.MarkUsageSeen(full)
			default:
				d.Park(full, o.LoggedIn != nil && !*o.LoggedIn)
			}
		}
	}
	if !d.IsCurrent(ctx, fence) {
		return false, superseded(host, "before the Claude quota refresh completed")
	}
	if touched {
		d.EmitHostChanged(ctx, fence)
	}
	if probeSucceeded {
		d.RefreshLoginExpiryOnProbe(ctx, host)
	}
	if sawMissing && !any {
		return false, nil
	}
	return any || !sawMissing, nil
}

func ForcedTarget(targets []ClaudeTarget, account *string) (ClaudeTarget, bool) {
	bare := func() (ClaudeTarget, bool) {
		for _, t := range targets {
			if t.Key == "claude" {
				return t, true
			}
		}
		return ClaudeTarget{}, false
	}
	if account == nil {
		return bare()
	}
	for _, t := range targets {
		for _, n := range t.Names {
			if n == *account {
				if t.LoginOnly {
					return bare()
				}
				return t, true
			}
		}
	}
	return ClaudeTarget{}, false
}

func ForceProbeClaude[F any](ctx context.Context, d ClaudeRefreshDeps[F], host string, account *string) (string, *qm.Quota, error) {
	unlock := d.LockProbe(host)
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return "", nil, &ClaudeForceProbeError{Msg: fmt.Sprintf("unknown host `%s`", host)}
	}
	home, err := d.HomeForFence(ctx, fence)
	if err != nil {
		return "", nil, &ClaudeForceProbeError{Msg: err.Error()}
	}
	t, ok := ForcedTarget(d.ForcedTargets(ctx, host, home), account)
	if !ok {
		return "", nil, ErrClaudeUnknownAccount
	}
	full := qm.QuotaKey(host, t.Key)
	if !d.IsCurrent(ctx, fence) {
		return "", nil, &ClaudeForceProbeError{Msg: superseded(host, "while preparing the Claude quota probe").Error()}
	}
	o, perr := d.ProbeAccount(ctx, host, home, t, true, fence)
	if perr != nil {
		return "", nil, &ClaudeForceProbeError{Msg: perr.Error()}
	}
	if o == nil {
		return "", nil, ErrClaudeNotInstalled
	}
	touched := false
	for _, name := range t.Names {
		if d.RecordProbeIdentity(ctx, host, name, o, fence) {
			touched = true
		}
	}
	if !d.IsCurrent(ctx, fence) {
		return "", nil, &ClaudeForceProbeError{Msg: superseded(host, "before the Claude quota result could be applied").Error()}
	}
	if touched {
		d.EmitHostChanged(ctx, fence)
	}
	if o.Quota == nil {
		return "", nil, &ClaudeForceProbeError{Msg: fmt.Sprintf("claude `/usage` reported no plan lines (logged_in = %v)", fmtOptBool(o.LoggedIn))}
	}
	d.Unpark(full)
	d.MarkUsageSeen(full)
	d.RefreshLoginExpiryOnProbe(ctx, host)
	if stored, ok := d.StoredQuota(full); ok {
		return full, stored, nil
	}
	return full, o.Quota, nil
}

func fmtOptBool(b *bool) string {
	if b == nil {
		return "None"
	}
	return fmt.Sprintf("Some(%v)", *b)
}
