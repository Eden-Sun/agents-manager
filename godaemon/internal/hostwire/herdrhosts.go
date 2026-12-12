package hostwire

import "context"

type HerdrSessions struct{ *Sessions }

func (s HerdrSessions) SessionForHost(_ context.Context, host string) string {
	session, _ := s.Sessions.SessionForHost(host)
	return session
}

func (s HerdrSessions) SessionConnected(_ context.Context, host, session string) bool {
	return s.Sessions.SessionConnected(host, session)
}
