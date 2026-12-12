package main

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type museFixtureTools struct{}

func (museFixtureTools) Snapshot(string) (tools.HostTools, bool) {
	path := "/fixture/muse"
	return tools.HostTools{Tools: map[string]tools.ToolInfo{"muse": {Path: &path, Installed: true}}}, true
}

func TestMuseWindowLive(t *testing.T) {
	const empty = `{"allowance":null,"reason":"server_sent_no_usage","schemaVersion":1}`
	for _, tc := range []struct {
		name, output                     string
		seed, expired, identity, failure bool
	}{
		{"reset", empty, true, true, false, false},
		{"keep", empty, true, false, false, false},
		{"unknown", empty, false, false, false, false},
		{"identity", empty, true, true, true, false},
		{"garbage", "garbage", false, false, false, true},
		{"other", `{"reason":"server_sent_no_usage_other"}`, false, false, false, true},
		{"logout", "not logged in", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := cacheLiveCore(t)
			d := c.hostSvc.muse
			d.Tools = museFixtureTools{}
			d.CLI = func(context.Context, string, *string, string) (string, error) { return tc.output, nil }
			key := "muse"
			if tc.identity {
				key = "muse:secondary"
			}
			d.Identities = func(context.Context, string) []tools.Identity {
				if tc.identity {
					return []tools.Identity{{Kind: "muse", Name: "secondary"}}
				}
				return nil
			}
			d.IdentityHome = func(context.Context, string, *string, string, string) (*string, error) {
				home := "/fixture/secondary"
				return &home, nil
			}
			now := c.rt.Clock.Now()
			past, future := quota.FormatTime(now.Add(-time.Hour)), quota.FormatTime(now.Add(time.Hour))
			reset := future
			if tc.expired {
				reset = past
			}
			s := c.run.quotaStore
			if tc.seed {
				s.Set("local", key, quota.Quota{Source: "muse-usage", UpdatedAt: past, FiveHour: &quota.Window{UsedPct: 99.9, ResetsAt: &reset}, SevenDay: &quota.Window{UsedPct: 43, ResetsAt: &future}})
			}
			ok, err := d.RefreshMuseIfDue(context.Background(), "local")
			if (err != nil) != tc.failure || d.Backoff.CoolingDown("local") != tc.failure || !tc.failure && (ok == nil || !*ok) {
				t.Fatalf("refresh=%v err=%v", ok, err)
			}
			q, found := s.Get(key)
			if found != tc.seed {
				t.Fatalf("found=%v", found)
			}
			if !found {
				return
			}
			if quota.ReadingIsStale(&q, s.IsStale(key), now) || q.SevenDay.UsedPct != 43 || *q.SevenDay.ResetsAt != future {
				t.Fatalf("stale or lost weekly quota: %+v", q)
			}
			w := q.FiveHour
			if tc.expired && (w.UsedPct != 0 || w.ResetsAt != nil) || !tc.expired && (w.UsedPct != 99.9 || *w.ResetsAt != future) {
				t.Fatalf("five hour: %+v", w)
			}
		})
	}
}
