package quota

import (
	"context"
	"errors"
	"fmt"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

var ErrToolsSuperseded = errors.New("tools detection superseded")

type AgyProbeFail struct {
	AuthRequired bool
	Reason       string
	Message      string
}

type AgyBucket struct {
	Key   string
	Quota *qm.Quota
}

type AgyIdentity struct {
	Name string
	Kind string
	Env  map[string]string
}

type AgyRefreshDeps[F any] interface {
	LockProbe(key string) func()
	Fence(ctx context.Context, host string) (F, bool)
	IsCurrent(ctx context.Context, fence F) bool
	ToolsDetected(ctx context.Context, host string) bool
	DetectTools(ctx context.Context, host string) error
	CachedPath(ctx context.Context, host, tool string) (string, bool)
	HomeForFence(ctx context.Context, fence F) (string, error)
	KindDisabled(ctx context.Context, host, kind string) bool
	DisabledIdentities(ctx context.Context, host, kind string) []string
	IdentityLoggedIn(ctx context.Context, host, name string) *bool
	Identities(ctx context.Context, host string) []AgyIdentity
	Probe(ctx context.Context, host string, fence F, exe string, env map[string]string) ([]AgyBucket, *AgyProbeFail)
	IdentityEnv(idn AgyIdentity, home string) map[string]string
	SetFenced(ctx context.Context, host, base string, q *qm.Quota, fence F) error
	Forget(ctx context.Context, full string)
	RecordProbeResult(ctx context.Context, host string, fence F, fail *AgyProbeFail)
	RecordIdentityLoggedOut(ctx context.Context, host, name string, fence F) bool
	EmitHostChanged(ctx context.Context, fence F)
	BackoffActive(key string, fence F) bool
	ClearIdentityBackoff(key string)
	ClearBackoffSameFence(key string, fence F)
	SetBackoff(key string, d time.Duration, fence F)
	Sleep(ctx context.Context, d time.Duration)
}

func RefreshAgyFenced[F any](ctx context.Context, d AgyRefreshDeps[F], host string) (*F, bool, *AgyFailure) {
	unlock := d.LockProbe(host + "#agy")
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok {
		return nil, false, &AgyFailure{Err: fmt.Errorf("unknown host `%s`", host)}
	}
	v, fail := AgyRefreshWithFence(ctx, d, host, fence)
	return &fence, v, fail
}

func RefreshAgy[F any](ctx context.Context, d AgyRefreshDeps[F], host string) (bool, error) {
	_, v, fail := RefreshAgyFenced(ctx, d, host)
	RefreshAgyIdentities(ctx, d, host)
	if fail != nil {
		return false, fail.Err
	}
	return v, nil
}

func AgyRefreshWithFence[F any](ctx context.Context, d AgyRefreshDeps[F], host string, fence F) (bool, *AgyFailure) {
	if !d.ToolsDetected(ctx, host) {
		retries := 0
		for {
			err := d.DetectTools(ctx, host)
			cacheHasHost := d.ToolsDetected(ctx, host)
			if err == nil {
				break
			}
			if !errors.Is(err, ErrToolsSuperseded) {
				return false, &AgyFailure{Err: err}
			}
			next := SupersededNextStep(retries, cacheHasHost)
			if next == SupersededReuse {
				break
			}
			if next == SupersededGiveUp {
				return false, &AgyFailure{Err: err, Superseded: true}
			}
			retries++
			d.Sleep(ctx, AgySupersededRetryAfter)
		}
	}
	if !d.IsCurrent(ctx, fence) {
		return false, &AgyFailure{Err: fmt.Errorf("host `%s` changed before its agy quota probe", host), Superseded: true}
	}
	exe, ok := d.CachedPath(ctx, host, "agy")
	if !ok {
		return false, nil
	}
	buckets, fail := d.Probe(ctx, host, fence, exe, map[string]string{})
	if fail != nil {
		superseded := !fail.AuthRequired && fail.Reason == "superseded"
		if !superseded {
			d.RecordProbeResult(ctx, host, fence, fail)
		}
		var err error
		if fail.AuthRequired {
			err = fmt.Errorf("agy on %s is not logged in (`agy -p /usage` printed `Authentication required`)", host)
		} else {
			err = errors.New(fail.Message)
		}
		return false, &AgyFailure{Err: err, Superseded: superseded}
	}
	for _, b := range buckets {
		if err := d.SetFenced(ctx, host, b.Key, b.Quota, fence); err != nil {
			return false, &AgyFailure{Err: err, Superseded: true}
		}
	}
	d.RecordProbeResult(ctx, host, fence, nil)
	return true, nil
}

func agyIdentityBase(name string) string {
	return qm.QuotaBaseDefaultAware("agy", &name, false)
}

func RefreshAgyIdentities[F any](ctx context.Context, d AgyRefreshDeps[F], host string) {
	unlock := d.LockProbe(host + "#agy")
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok || d.KindDisabled(ctx, host, "agy") {
		return
	}
	exe, ok := d.CachedPath(ctx, host, "agy")
	if !ok {
		return
	}
	home, err := d.HomeForFence(ctx, fence)
	if err != nil {
		return
	}
	off := map[string]bool{}
	for _, n := range d.DisabledIdentities(ctx, host, "agy") {
		off[n] = true
	}
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "agy" {
			continue
		}
		if !d.IsCurrent(ctx, fence) {
			return
		}
		if off[idn.Name] || qm.IdentitySharesDefault("agy", idn.Env) {
			continue
		}
		base := agyIdentityBase(idn.Name)
		full := qm.QuotaKey(host, base)
		if li := d.IdentityLoggedIn(ctx, host, idn.Name); li != nil && !*li {
			d.Forget(ctx, full)
			continue
		}
		backoffKey := host + "#" + base
		if d.BackoffActive(backoffKey, fence) {
			continue
		}
		if !agyProbeIdentity(ctx, d, host, fence, exe, home, idn, base, backoffKey) {
			return
		}
	}
}

func OnAgyIdentityLoggedIn[F any](ctx context.Context, d AgyRefreshDeps[F], host, name string) {
	unlock := d.LockProbe(host + "#agy")
	defer unlock()
	fence, ok := d.Fence(ctx, host)
	if !ok || d.KindDisabled(ctx, host, "agy") {
		return
	}
	for _, n := range d.DisabledIdentities(ctx, host, "agy") {
		if n == name {
			return
		}
	}
	exe, ok := d.CachedPath(ctx, host, "agy")
	if !ok {
		return
	}
	home, err := d.HomeForFence(ctx, fence)
	if err != nil {
		return
	}
	for _, idn := range d.Identities(ctx, host) {
		if idn.Kind != "agy" || idn.Name != name {
			continue
		}
		if qm.IdentitySharesDefault("agy", idn.Env) {
			return
		}
		base := agyIdentityBase(idn.Name)
		backoffKey := host + "#" + base
		d.ClearBackoffSameFence(backoffKey, fence)
		agyProbeIdentity(ctx, d, host, fence, exe, home, idn, base, backoffKey)
		return
	}
}

func agyProbeIdentity[F any](ctx context.Context, d AgyRefreshDeps[F], host string, fence F, exe, home string, idn AgyIdentity, base, backoffKey string) bool {
	rows, fail := d.Probe(ctx, host, fence, exe, d.IdentityEnv(idn, home))
	if fail == nil {
		if len(rows) > 0 {
			if err := d.SetFenced(ctx, host, base, rows[0].Quota, fence); err != nil {
				return false
			}
		}
		d.ClearIdentityBackoff(backoffKey)
		return true
	}
	switch IdentityFailPlanOf(fail.AuthRequired) {
	case IdentityMarkLoggedOut:
		if d.RecordIdentityLoggedOut(ctx, host, idn.Name, fence) {
			d.EmitHostChanged(ctx, fence)
		}
		d.ClearIdentityBackoff(backoffKey)
	case IdentityCooldown:
		d.SetBackoff(backoffKey, AgyRetryAfterFailure, fence)
	}
	return true
}
