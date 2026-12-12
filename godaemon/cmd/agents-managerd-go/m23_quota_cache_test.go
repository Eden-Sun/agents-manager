package main

import (
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func TestClaudeQuotaProbeRecordsLoginAndExpiryOnlyForTheCurrentHost(t *testing.T) {
	ctx := t.Context()
	const host, account = "fixture-host", "fixture-account"
	c := &core{hosts: hostsWiring{auth: hostauth.New(t.TempDir(), hostauth.Hooks{}), tools: tools.NewCache()}}
	authority, cache := c.hosts.auth, c.hosts.tools
	q := &quotaRun{c: c}
	cfg := hosts.HostCfg{Name: host, SSH: "fixture-first"}
	authority.Apply([]hosts.HostCfg{cfg})
	old, err := authority.Fence(ctx, host)
	if err != nil || old == nil {
		t.Fatalf("original fence = %v, %v", old, err)
	}
	seed := func(fresh bool) {
		t.Helper()
		f, err := authority.Fence(ctx, host)
		if err != nil || f == nil {
			t.Fatalf("fixture fence = %v %v", f, err)
		}
		if fresh && f.SameAuthority(*old) {
			t.Fatal("replacement did not change the authority")
		}
		ht := tools.HostTools{Identities: map[string]tools.IdentityInfo{account: {Name: account, Kind: "claude"}}}
		if !cache.Publish(ctx, authority, host, ht, *f) {
			t.Fatal("could not seed the tool cache")
		}
	}
	seed(false)
	logged, end := true, int64(1900000000)
	if !q.recordClaude(ctx, host, account, rq.ClaudeProbeOutcome{LoggedIn: &logged, ExpirySet: true, ExpiresAt: &end}, *old) {
		t.Fatal("current result was not recorded")
	}
	ht, _ := cache.Snapshot(host)
	got := ht.Identities[account]
	if got.LoggedIn == nil || !*got.LoggedIn || got.LoginExpiresAt == nil || *got.LoginExpiresAt != end {
		t.Fatalf("cache got %+v", got)
	}
	cfg.SSH = "fixture-second"
	authority.Apply([]hosts.HostCfg{cfg})
	seed(true)
	before, _ := cache.Snapshot(host)
	if q.recordClaude(ctx, host, account, rq.ClaudeProbeOutcome{LoggedIn: &logged, ExpirySet: true, ExpiresAt: &end}, *old) {
		t.Fatal("a stale result was allowed to modify the replacement host")
	}
	after, _ := cache.Snapshot(host)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("replacement cache changed: before %+v, after %+v", before, after)
	}
}
