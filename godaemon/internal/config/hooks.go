package config

import "context"

type Hooks interface {
	ValidateProjection(next Config) error
	AuditExternalChange(ctx context.Context, path string, old, next Config)
	AuditWrite(ctx context.Context, path string, old, next Config)
}

type noHooks struct{}

func (noHooks) ValidateProjection(Config) error                             { return nil }
func (noHooks) AuditExternalChange(context.Context, string, Config, Config) {}
func (noHooks) AuditWrite(context.Context, string, Config, Config)          {}

func (s *Store) SetHooks(h Hooks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h == nil {
		h = noHooks{}
	}
	s.hooks = h
}
