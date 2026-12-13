package deps

func servedByGo(_, _, group string) bool {
	return standalone() || group == "" || P2GroupEnabled(group)
}

func ServedByGo(method, pattern string) bool {
	routeMetaMu.RLock()
	group, ok := "", false
	for _, r := range routeMeta {
		if r.method == method && r.pattern == pattern {
			group, ok = r.group, true
		}
	}
	routeMetaMu.RUnlock()
	if !ok {
		return false
	}
	return servedByGo(method, pattern, group)
}
