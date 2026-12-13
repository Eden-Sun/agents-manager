package axumjson

func QueryMap(raw string) map[string]string {
	out := map[string]string{}
	for _, pair := range ParsePairs(raw) {
		out[pair[0]] = pair[1]
	}
	return out
}
