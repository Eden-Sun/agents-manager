package promptcache

const ResumeCacheKey = "_agm_resume_cache"

func ResumeCacheOf(statusJSON string) map[string]any {
	v, ok := decodeObject(statusJSON)
	if !ok {
		return nil
	}
	m, _ := v[ResumeCacheKey].(map[string]any)
	return m
}
