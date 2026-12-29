package quota

import "strings"

func ModelFamily(model string) (string, bool) {
	m := strings.ToLower(model)
	for _, f := range []string{"fable", "opus", "sonnet", "haiku"} {
		if strings.Contains(m, f) {
			return f, true
		}
	}
	return "", false
}

func modelOfBucket(bucket string) (string, bool) {
	switch bucket {
	case "fable", "opus", "sonnet":
		return bucket, true
	}
	return "", false
}

func IsClaudeGPTModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "claude-") || strings.HasPrefix(m, "gpt-")
}

func BucketBlocksModel(bucket, model *string) bool {
	if bucket != nil {
		switch *bucket {
		case AgyClaudeGPTBucket, AgyClaudeGPTWeeklyBucket:
			return model == nil || IsClaudeGPTModel(*model)
		case AgyGeminiBucket, AgyGeminiWeeklyBucket:
			return model == nil || !IsClaudeGPTModel(*model)
		}
	}
	if bucket == nil {
		return true
	}
	only, ok := modelOfBucket(*bucket)
	if !ok {
		return true
	}
	if model == nil {
		return true
	}
	family, ok := ModelFamily(*model)
	if !ok {
		return true
	}
	return family == only
}

func LimitHitBlocksModel(hit *LimitHit, model *string) bool {
	return BucketBlocksModel(hit.Bucket, model)
}

func PoolView(kind string, model *string, q *Quota) Quota {
	if kind != "agy" || model == nil || !IsClaudeGPTModel(*model) {
		return *q
	}
	return claudeGPTView(q)
}

func claudeGPTView(q *Quota) Quota {
	view := q.Clone()
	view.FiveHour = q.ClaudeGPTFiveHour.Clone()
	view.SevenDay = q.ClaudeGPTWeekly.Clone()
	return view
}

func IsRetiredAgyQuotaKey(key string) bool {
	return key == "agy:claude-gpt" || strings.HasSuffix(key, "/agy:claude-gpt")
}
