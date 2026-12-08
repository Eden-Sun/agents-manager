package quota

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const CreditExpiryEvery = 10 * time.Minute

const CreditExpiryWindowHours = 24

var userTZ = time.FixedZone("UTC+8", 8*3600)

type Due struct {
	Key       string
	ID        string
	Title     *string
	ExpiresAt time.Time
}

func DueCredits(quotas map[string]qm.Quota, stale map[string]bool, now time.Time) []Due {
	horizon := now.Add(CreditExpiryWindowHours * time.Hour)
	keys := make([]string, 0, len(quotas))
	for k := range quotas {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	var out []Due
	for _, key := range keys {
		q := quotas[key]
		kind := key
		if i := strings.LastIndex(kind, "/"); i >= 0 {
			kind = kind[i+1:]
		}
		if i := strings.Index(kind, ":"); i >= 0 {
			kind = kind[:i]
		}
		if kind != "codex" || stale[key] {
			continue
		}
		if q.ResetCredits == nil {
			continue
		}
		for _, c := range q.ResetCredits.Credits {
			if c.ID == "" || (c.Status != "available" && c.Status != "redeeming") {
				continue
			}
			if c.ExpiresAt == nil {
				continue
			}
			at, ok := parseUTC(*c.ExpiresAt)
			if !ok {
				continue
			}
			if !at.After(now) || at.After(horizon) {
				continue
			}
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			out = append(out, Due{Key: key, ID: c.ID, Title: c.Title, ExpiresAt: at})
		}
	}
	return out
}

func creditLabel(key string) string {
	host, rest := "", key
	if i := strings.Index(key, "/"); i >= 0 {
		host, rest = key[:i], key[i+1:]
	}
	identity, hasIdentity := "", false
	if i := strings.Index(rest, ":"); i >= 0 {
		identity, hasIdentity = rest[i+1:], true
	}
	switch {
	case hasIdentity && host == "":
		return identity
	case hasIdentity:
		return identity + " @" + host
	case host == "":
		return rest
	}
	return rest + " @" + host
}

func CreditExpiryMessage(d Due, now time.Time) string {
	when := d.ExpiresAt.In(userTZ).Format("01/02 15:04")
	hours := (int64(d.ExpiresAt.Sub(now)/time.Minute) + 59) / 60
	title := "Reset"
	if d.Title != nil {
		title = *d.Title
	}
	return "codex 重置券『" + title + "』" + when + " (+8) 到期（約 " + strconv.FormatInt(hours, 10) + " 小時後；" + creditLabel(d.Key) + "），在 codex 用 /status → Reset usage"
}

func CreditExpiryEventKey(id string) string {
	return "ops_alert:daemon:codex_reset_credit_expiring:" + id
}

type CreditExpiryAlerts interface {
	PushCreditExpiring(ctx context.Context, eventKey, key, text string) (bool, error)
}

type CreditExpiryReport func(key, id string, err error)

func TickCreditExpiry(ctx context.Context, clock ports.Clock, alerts CreditExpiryAlerts, quotas map[string]qm.Quota, stale map[string]bool, report CreditExpiryReport) int {
	now := clock.Now()
	pushed := 0
	for _, d := range DueCredits(quotas, stale, now) {
		ok, err := alerts.PushCreditExpiring(ctx, CreditExpiryEventKey(d.ID), d.Key, CreditExpiryMessage(d, now))
		switch {
		case err != nil:
			if report != nil {
				report(d.Key, d.ID, err)
			}
		case ok:
			pushed++
		}
	}
	return pushed
}

func RunCreditExpiryTicker(ctx context.Context, clock ports.Clock, every time.Duration, snapshot func() (map[string]qm.Quota, map[string]bool), alerts CreditExpiryAlerts, report CreditExpiryReport) {
	for {
		quotas, stale := snapshot()
		TickCreditExpiry(ctx, clock, alerts, quotas, stale, report)
		select {
		case <-ctx.Done():
			return
		case <-clock.After(every):
		}
	}
}
