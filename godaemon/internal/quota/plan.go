package quota

import (
	"strings"
	"time"
)

const planEvidenceMaxAge = 24 * time.Hour

func (s *Store) PlanForAccount(ids Identities, host, kind string, identity *string) (string, bool) {
	if s == nil {
		return "", false
	}
	q, ok := s.Get(QuotaKey(host, QuotaBaseForHost(ids, host, kind, identity)))
	if !ok || q.Plan == nil {
		return "", false
	}
	plan := strings.TrimSpace(*q.Plan)
	if plan == "" {
		return "", false
	}
	if q.PlanObservedAt == nil {
		return "", false
	}
	observed, valid := ParseUTC(*q.PlanObservedAt)
	if !valid || clock().Sub(observed) > planEvidenceMaxAge {
		return "", false
	}
	return plan, true
}
