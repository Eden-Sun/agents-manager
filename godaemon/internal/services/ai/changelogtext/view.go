package changelogtext

func bare(enabled bool, status string) map[string]any {
	return map[string]any{
		"enabled": enabled, "status": status, "fingerprint": nil, "summary": []string{}, "sections": []outSection{}, "coverage": nil,
		"truncated_input": false, "included_versions": []string{}, "omitted_versions": []string{}, "error_kind": nil, "error": nil,
		"retry_after": nil, "model": nil, "requested_model": nil, "lang": nil, "attempts": []any{},
	}
}

func failedView(kind, why string) map[string]any {
	v := bare(true, stateFailed)
	v["error_kind"], v["error"] = kind, why
	return v
}

func budgetView(why, retryAfter string) map[string]any {
	v := failedView("budget", why)
	v["retry_after"] = retryAfter
	return v
}

func (p plan) view(status string) map[string]any {
	v := bare(true, status)
	v["fingerprint"], v["lang"] = p.fp, p.lim.lang
	v["included_versions"], v["omitted_versions"], v["truncated_input"] = p.versions(), p.omitted, p.truncated
	return v
}

func (p plan) absentView() map[string]any {
	v := p.view("absent")
	v["coverage"] = p.coverage()
	return v
}

func jobView(enabled bool, j job, attemptsRetryAt string) map[string]any {
	v := map[string]any{
		"enabled": enabled, "status": j.state(), "fingerprint": j.Fingerprint, "summary": j.Summary, "sections": j.Sections,
		"coverage": j.Coverage, "truncated_input": j.TruncatedInput, "included_versions": j.IncludedVersions, "omitted_versions": j.OmittedVersions,
		"error_kind": nil, "error": nil, "retry_after": nil, "model": nil, "requested_model": nil, "lang": j.Lang, "attempts": j.Attempts,
	}
	if a := j.last(); a != nil {
		v["error_kind"], v["error"], v["retry_after"] = a.ErrorKind, a.Error, a.RetryAfter
		v["model"], v["requested_model"] = a.Model, a.RequestedModel
	}
	if attemptsRetryAt != "" {
		v["status"], v["error_kind"], v["error"], v["retry_after"] = stateFailed, "budget", "attempts", attemptsRetryAt
	}
	return v
}
