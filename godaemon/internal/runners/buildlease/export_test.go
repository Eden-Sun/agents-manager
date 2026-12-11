package buildlease

const (
	SQLReapExpiredHeld  = sqlReapExpiredHeld
	SQLReapStaleWaiting = sqlReapStaleWaiting
	SQLAhead            = sqlAhead
	SQLRenew            = sqlRenew
)

func SetCriticalHook(fn func(string)) func() {
	prev := criticalHook
	criticalHook = fn
	return func() { criticalHook = prev }
}
