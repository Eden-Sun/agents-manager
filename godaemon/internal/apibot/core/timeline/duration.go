package timeline

func DurationMS(completed, created string) *uint64 { return parseDeltaMS(completed, created) }
