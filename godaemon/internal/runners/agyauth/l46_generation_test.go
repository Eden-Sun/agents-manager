package agyauth

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostauth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type l46Store map[string]bool

func (s l46Store) Get(key string) (quota.Quota, bool) { return quota.Quota{}, s[key] }
func (s l46Store) Forget(key string)                  { delete(s, key) }
func (s l46Store) SetFenced(string, string, quota.Quota, *quota.Fence) error {
	panic("unexpected quota write")
}

func TestL46OnlyTheCurrentGenerationCanLogOutTheRunsOwnIdentity(t *testing.T) {
	ctx := t.Context()
	m := hostauth.New(t.TempDir(), hostauth.Hooks{})
	replace := func(target string) ports.HostFence {
		m.Apply([]hosts.HostCfg{{Name: "remote", SSH: target}})
		f, err := m.Fence(ctx, "remote")
		if err != nil || f == nil {
			t.Fatalf("fence=%v err=%v", f, err)
		}
		return *f
	}
	old, current := replace("before"), replace("after")
	if old.Generation == current.Generation {
		t.Fatal("host did not change")
	}
	store := l46Store{"remote/agy": true, "remote/agy:own": true, "remote/agy:other": true}
	var events []string
	loggedIn := true
	d := &rq.AgyDeps{RunIfCurrent: m.RunIfCurrent, Store: store,
		RecordIdentityLogin: func(_ context.Context, host, name string, f ports.HostFence, in bool) bool {
			if f != current || host != "remote" || name != "own" || in {
				t.Fatalf("unexpected login write %s %s %+v %t", host, name, f, in)
			}
			changed := loggedIn
			loggedIn = false
			return changed
		},
		EmitHostChanged: func(_ context.Context, f ports.HostFence) {
			if f != current {
				t.Fatal(f)
			}
			events = append(events, "host_changed")
		},
	}
	own, other := "own", "other"
	svc, err := New(Deps{
		Agy:             func() *rq.AgyDeps { return d },
		BillingIdentity: func(context.Context, db.Bot) (*string, error) { return &own, nil },
		Identity: func(_ context.Context, host, name string) *ports.IdentityInfo {
			if host != "remote" {
				t.Fatal(host)
			}
			return &ports.IdentityInfo{Name: name, Kind: "agy", Env: map[string]string{"HOME": "/fixture/" + name}}
		},
		Emit: func(_ context.Context, k string, p map[string]any) {
			if p["quota"] != nil || p["host"] != "remote" {
				t.Fatal(p)
			}
			events = append(events, k+" "+p["kind"].(string))
		},
		Push: func(_ context.Context, host, kind, id string) { events = append(events, host+" "+kind+" "+id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	bot := db.Bot{ID: "b", Kind: "agy", Identity: &other}
	svc.OnTurnAuthFailure(ctx, bot, old)
	if len(events) != 0 || len(store) != 3 || !loggedIn {
		t.Fatalf("stale failure: %v %v %t", events, store, loggedIn)
	}
	svc.OnTurnAuthFailure(ctx, bot, current)
	svc.OnTurnAuthFailure(ctx, bot, current)
	if loggedIn || !store["remote/agy"] || !store["remote/agy:other"] || store["remote/agy:own"] || !slices.Equal(events, []string{"quota_updated remote/agy:own", "host_changed", "remote agy own"}) {
		t.Fatalf("current failure: %v %v %t", events, store, loggedIn)
	}
}
