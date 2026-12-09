package config

type Hooks interface {
	ValidateProjection(next Config) error
	AuditExternalChange(path string, old, next Config)
	AuditWrite(path string, old, next Config)
}

type noHooks struct{}

func (noHooks) ValidateProjection(Config) error            { return nil }
func (noHooks) AuditExternalChange(string, Config, Config) {}
func (noHooks) AuditWrite(string, Config, Config)          {}

func (s *Store) SetHooks(h Hooks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h == nil {
		h = noHooks{}
	}
	s.hooks = h
}
