package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
)

type liveStopResponse struct {
	http.ResponseWriter
	status int
	reason string
	what   string
	run    string
}

func (s *liveStopResponse) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *liveStopResponse) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *liveStopResponse) Write(p []byte) (int, error) {
	if s.status >= 400 {
		var b struct {
			Error, Reason, What, Message string
			Run                          string `json:"run_id"`
		}
		if json.Unmarshal(p, &b) == nil {
			s.reason, s.what, s.run = b.Reason, b.What, b.Run
			if s.reason == "" {
				s.reason = b.Error
			}
			switch {
			case s.status == http.StatusUnauthorized:
				s.reason = "unauthorized"
			case strings.HasPrefix(b.Message, "no Herdr session is available for run"):
				s.reason = "no_herdr_session"
			case strings.HasPrefix(b.Message, "stop_not_confirmed:"):
				s.reason = "stop_not_confirmed"
			}
		}
	}
	return s.ResponseWriter.Write(p)
}

func observeLiveStop(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/bots/") || !strings.HasSuffix(r.URL.Path, "/stop") {
			next.ServeHTTP(w, r)
			return
		}
		bot := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/bots/"), "/stop")
		if bot == "" || strings.Contains(bot, "/") {
			next.ServeHTTP(w, r)
			return
		}
		s := &liveStopResponse{ResponseWriter: w}
		next.ServeHTTP(s, r)
		if s.status == http.StatusNoContent {
			s.reason = "no_active_run"
		}
		if s.status >= 400 || s.status == http.StatusNoContent {
			if s.reason == "" {
				s.reason = http.StatusText(s.status)
			}
			slog.Warn("bot stop refused", "bot", bot, "status", s.status, "reason", s.reason, "what", s.what, "run", s.run)
		}
	})
}
