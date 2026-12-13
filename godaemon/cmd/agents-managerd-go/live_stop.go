package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"path"
	"strings"
)

type liveStopResponse struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (s *liveStopResponse) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *liveStopResponse) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *liveStopResponse) Write(p []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	if s.status >= 400 && len(s.body) < 8192 {
		s.body = append(s.body, p...)
	}
	return s.ResponseWriter.Write(p)
}

func (s *liveStopResponse) refusal() (reason, what, run string) {
	var b struct {
		Error, Reason, What, Message string
		Run                          string `json:"run_id"`
	}
	if json.Unmarshal(s.body, &b) != nil {
		reason = http.StatusText(s.status)
		if s.status == http.StatusUnauthorized {
			reason = "unauthorized"
		}
		return reason, "", ""
	}
	reason, what, run = b.Reason, b.What, b.Run
	if reason == "" {
		reason = b.Error
	}
	switch {
	case s.status == http.StatusUnauthorized:
		reason = "unauthorized"
	case strings.HasPrefix(b.Message, "no Herdr session is available for run"):
		reason = "no_herdr_session"
	case strings.HasPrefix(b.Message, "stop_not_confirmed:"):
		reason = "stop_not_confirmed"
	}
	if reason == "" {
		reason = http.StatusText(s.status)
	}
	return reason, what, run
}

func observeLiveStop(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		if r.Method != http.MethodPost || !strings.HasPrefix(p, "/api/bots/") || !strings.HasSuffix(p, "/stop") {
			next.ServeHTTP(w, r)
			return
		}
		bot := strings.TrimSuffix(strings.TrimPrefix(p, "/api/bots/"), "/stop")
		if bot == "" || strings.Contains(bot, "/") {
			next.ServeHTTP(w, r)
			return
		}
		s := &liveStopResponse{ResponseWriter: w}
		next.ServeHTTP(s, r)
		switch {
		case s.status == http.StatusNoContent:
			slog.Warn("bot stop refused", "bot", bot, "status", s.status, "reason", "no_active_run")
		case s.status >= 400:
			reason, what, run := s.refusal()
			slog.Warn("bot stop refused", "bot", bot, "status", s.status, "reason", reason, "what", what, "run", run)
		}
	})
}
