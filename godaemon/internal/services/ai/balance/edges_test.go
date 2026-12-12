package balance

import (
	"math"
	"testing"
	"time"
)

func edgeNear(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) >= 1e-9 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func edgeThrough(t *testing.T, got *string, want string) {
	t.Helper()
	switch {
	case want == "" && got != nil:
		t.Errorf("ReportThrough = %q, want nil", *got)
	case want != "" && got == nil:
		t.Errorf("ReportThrough = nil, want %q", want)
	case want != "" && *got != want:
		t.Errorf("ReportThrough = %q, want %q", *got, want)
	}
}

func TestDailyOnTheAnchorDayCountsOnlyLocalSpend(t *testing.T) {
	anchor := contractTime(t, "2026-11-15T05:52:10Z")
	now := contractTime(t, "2026-11-15T15:00:00Z")
	buckets := []Bucket{contractBucket("2026-11-15T00:00:00Z", "2026-11-16T00:00:00Z", "1000")}
	attempts := []Attempt{
		{At: "2026-11-15T05:52:09Z", MicroUSD: 1000000},
		{At: "2026-11-15T05:52:10Z", MicroUSD: 250000},
		{At: "2026-11-15T14:00:00Z", MicroUSD: 500000},
		{At: "2026-11-15T14:30:00Z", MicroUSD: 2000000, Uncertain: true},
	}
	c, err := daily(10, anchor, buckets, attempts, now)
	if err != nil {
		t.Fatal(err)
	}
	edgeNear(t, "TDayLocalUSD", c.TDayLocalUSD, 0.75)
	edgeNear(t, "ReportUSD", c.ReportUSD, 0)
	edgeNear(t, "RecentLocalUSD", c.RecentLocalUSD, 0)
	edgeNear(t, "UncertainUSD", c.UncertainUSD, 2)
	edgeNear(t, "SpentUSD", c.SpentUSD, 0.75)
	edgeNear(t, "RemainingUSD", c.RemainingUSD, 9.25)
	edgeThrough(t, c.ReportThrough, "")
	if c.LocalSince != "2026-11-16T00:00:00.000Z" {
		t.Errorf("LocalSince = %q", c.LocalSince)
	}
}

func TestHourlyOnExactHourBoundaries(t *testing.T) {
	anchor := contractTime(t, "2026-11-15T06:00:00Z")
	now := contractTime(t, "2026-11-15T08:20:00Z")
	buckets := []Bucket{
		contractBucket("2026-11-15T06:00:00Z", "2026-11-15T07:00:00Z", "100"),
		contractBucket("2026-11-15T07:00:00Z", "2026-11-15T08:00:00Z", "50"),
		contractBucket("2026-11-15T08:00:00Z", "2026-11-15T09:00:00Z", "900"),
	}
	attempts := []Attempt{
		{At: "2026-11-15T05:59:59Z", MicroUSD: 9000000},
		{At: "2026-11-15T06:00:00Z", MicroUSD: 9000000},
		{At: "2026-11-15T07:59:59Z", MicroUSD: 9000000},
		{At: "2026-11-15T08:00:00Z", MicroUSD: 500000},
	}
	cases := []struct {
		name      string
		refreshed string
	}{
		{"refreshed on the hour", "2026-11-15T08:00:00Z"},
		{"refreshed after now", "2026-11-15T12:30:00Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refreshed := contractTime(t, tc.refreshed)
			c, err := hourly(10, anchor, buckets, &refreshed, attempts, now)
			if err != nil {
				t.Fatal(err)
			}
			edgeNear(t, "TDayLocalUSD", c.TDayLocalUSD, 0)
			edgeNear(t, "ReportUSD", c.ReportUSD, 1.5)
			edgeNear(t, "RecentLocalUSD", c.RecentLocalUSD, 0.5)
			edgeNear(t, "SpentUSD", c.SpentUSD, 2)
			edgeNear(t, "RemainingUSD", c.RemainingUSD, 8)
			edgeThrough(t, c.ReportThrough, "2026-11-15T08:00:00.000Z")
			if c.LocalSince != "2026-11-15T08:00:00.000Z" {
				t.Errorf("LocalSince = %q", c.LocalSince)
			}
		})
	}
}

func TestHourlyRefreshedBeforeTheFirstFullHourUsesLocalOnly(t *testing.T) {
	anchor := contractTime(t, "2026-11-15T05:52:10Z")
	now := contractTime(t, "2026-11-15T07:00:00Z")
	refreshed := time.Date(2026, 11, 15, 5, 55, 0, 0, time.UTC)
	buckets := []Bucket{contractBucket("2026-11-15T05:00:00Z", "2026-11-15T06:00:00Z", "900")}
	attempts := []Attempt{
		{At: "2026-11-15T05:55:00Z", MicroUSD: 400000},
		{At: "2026-11-15T06:10:00Z", MicroUSD: 1000000},
	}
	c, err := hourly(10, anchor, buckets, &refreshed, attempts, now)
	if err != nil {
		t.Fatal(err)
	}
	edgeNear(t, "TDayLocalUSD", c.TDayLocalUSD, 0.4)
	edgeNear(t, "ReportUSD", c.ReportUSD, 0)
	edgeNear(t, "RecentLocalUSD", c.RecentLocalUSD, 1)
	edgeNear(t, "SpentUSD", c.SpentUSD, 1.4)
	edgeThrough(t, c.ReportThrough, "")
	if c.LocalSince != "2026-11-15T06:00:00.000Z" {
		t.Errorf("LocalSince = %q", c.LocalSince)
	}
}
