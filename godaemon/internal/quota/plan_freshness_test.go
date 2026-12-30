package quota

import (
	"testing"
	"time"
)

type fakePlanIdentities struct{}

func (fakePlanIdentities) IdentityForHost(host, name string) (IdentityCfg, bool) {
	return IdentityCfg{Name: name, Kind: "muse"}, true
}
func (fakePlanIdentities) HostToolsDetected(host string) bool { return false }

func planStore(t *testing.T, plan string, observedAt *string, updatedAt string) *Store {
	t.Helper()
	s := NewStore("", fakePlanIdentities{}, nil, nil, nil)
	key := QuotaKey(LocalHost, QuotaBaseForHost(fakePlanIdentities{}, LocalHost, "muse", nil))
	s.quotas[key] = Quota{Plan: &plan, PlanObservedAt: observedAt, UpdatedAt: updatedAt, Source: "test", Host: LocalHost}
	return s
}

func TestPlanForAccountFreshness(t *testing.T) {
	const restricted = "Muse Code Everyday Usage"
	now := time.Now().UTC()
	fresh := FormatTime(now.Add(-time.Hour))
	stale := FormatTime(now.Add(-25 * time.Hour))

	if plan, ok := planStore(t, restricted, &fresh, fresh).PlanForAccount(fakePlanIdentities{}, LocalHost, "muse", nil); !ok || plan != restricted {
		t.Fatalf("fresh plan evidence must be authoritative: %q %v", plan, ok)
	}
	if _, ok := planStore(t, restricted, &stale, FormatTime(now)).PlanForAccount(fakePlanIdentities{}, LocalHost, "muse", nil); ok {
		t.Fatal("a refreshed UpdatedAt must not revive a stale plan observation")
	}
	if _, ok := planStore(t, restricted, nil, FormatTime(now)).PlanForAccount(fakePlanIdentities{}, LocalHost, "muse", nil); ok {
		t.Fatal("a plan with no observation time must be unknown")
	}
	bad := "not-a-time"
	if _, ok := planStore(t, restricted, &bad, FormatTime(now)).PlanForAccount(fakePlanIdentities{}, LocalHost, "muse", nil); ok {
		t.Fatal("an unparseable observation time must be unknown")
	}
}
