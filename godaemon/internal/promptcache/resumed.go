package promptcache

import (
	"strings"
	"time"
)

func textOf(v any) *string {
	switch s := v.(type) {
	case string:
		return &s
	case *string:
		return s
	}
	return nil
}

func filled(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func (s *Store) follow(runID, sessionID string, resumed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(runID)
	dropped := false
	if e.sessionID != sessionID {
		dropped = e.usage != nil
		*e = entry{sessionID: sessionID}
	} else if e.resumed && !resumed {
		e.total = nil
	}
	e.resumed = resumed
	return dropped
}

func (e *entry) belongsTo(native, resume *string) bool {
	if !e.resumed {
		return true
	}
	if n := filled(native); n != "" {
		return n == e.sessionID
	}
	return filled(resume) == e.sessionID
}

func (s *Store) shownUsage(runID string, native, resume *string) (CodexUsage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil || e.usage == nil || !e.belongsTo(native, resume) {
		return CodexUsage{}, false
	}
	return *e.usage, true
}

func (s *Store) ResumedCall(runID string, native, resume *string) (last *time.Time, current bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[runID]
	if e == nil {
		return nil, true
	}
	if !e.belongsTo(native, resume) {
		return nil, false
	}
	if !e.resumed || e.usage == nil || e.usage.Input <= 0 || e.usage.Compacted {
		return nil, true
	}
	at := time.UnixMilli(e.usage.AtMs).UTC()
	return &at, true
}
