package quota

import "strings"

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
	return plan, true
}
