package quota

import (
	"time"
)

const (
	AgyRetryAfterFailure    = 15 * time.Minute
	AgySupersededRetryAfter = 15 * time.Second
	AgySupersededRetries    = 4
	AgyIdentityRecheck      = 10 * time.Minute
	AgyAuthDeniedCooldown   = 5 * time.Minute
)

type IdentityFailPlan int

const (
	IdentityMarkLoggedOut IdentityFailPlan = iota
	IdentityCooldown
)

func IdentityFailPlanOf(authRequired bool) IdentityFailPlan {
	if authRequired {
		return IdentityMarkLoggedOut
	}
	return IdentityCooldown
}

type SupersededNext int

const (
	SupersededReuse SupersededNext = iota
	SupersededRetry
	SupersededGiveUp
)

func SupersededNextStep(retriesUsed int, cacheHasHost bool) SupersededNext {
	switch {
	case cacheHasHost:
		return SupersededReuse
	case retriesUsed < AgySupersededRetries:
		return SupersededRetry
	}
	return SupersededGiveUp
}

func AgyStartsBackoff(superseded bool) bool {
	return !superseded
}

type Identity struct {
	Name string
	Kind string
}

func AgyIdentityNames(ids []Identity) []string {
	var out []string
	for _, id := range ids {
		if id.Kind == "agy" {
			out = append(out, id.Name)
		}
	}
	return out
}
