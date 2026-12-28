package db

import "strings"

func (r Run) UnconfirmedResume() (string, bool) {
	if r.ResumeSessionID == nil || r.NativeSessionID != nil && strings.TrimSpace(*r.NativeSessionID) != "" ||
		r.ResumeOutcome != nil && *r.ResumeOutcome == "mismatch" {
		return "", false
	}
	session := strings.TrimSpace(*r.ResumeSessionID)
	return session, session != ""
}
