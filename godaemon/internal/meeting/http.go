package meeting

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 262144))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		respond(w, 503, map[string]string{"error": "meeting_unavailable"})
		return
	}
	pattern := r.Pattern
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if pattern == "GET /api/meeting/captions" {
			var after uint64
			if q := r.URL.Query(); q.Has("after") {
				n, err := strconv.ParseUint(q.Get("after"), 10, 64)
				if err != nil {
					respond(w, 400, map[string]string{"error": "invalid_cursor"})
					return
				}
				after = n
			}
			respond(w, 200, map[string]any{"captions": s.Captions(after)})
			return
		}
		respond(w, 200, map[string]any{"meeting": s.Current()})
		return
	}
	var v Meeting
	var err error
	status := http.StatusOK
	switch pattern {
	case "POST /api/bots/{id}/meeting/briefing":
		status = http.StatusAccepted
		v, err = s.Prepare(r.Context(), r.PathValue("id"))
	case "POST /api/bots/{id}/meeting":
		var b struct {
			Link, Password, Briefing string
			Minutes                  *int
		}
		if !decode(w, r, &b) {
			err = ErrInvalid
			break
		}
		minutes := 30
		if b.Minutes != nil {
			minutes = *b.Minutes
		}
		if minutes < 5 || minutes > 120 {
			err = ErrInvalid
			break
		}
		status = http.StatusAccepted
		v, err = s.Start(r.Context(), r.PathValue("id"), b.Link, b.Password, b.Briefing, minutes)
	case "POST /api/meeting/gates":
		var b struct{ Listen, Speak *bool }
		if !decode(w, r, &b) || b.Listen == nil || b.Speak == nil {
			err = ErrInvalid
			break
		}
		v, err = s.Gates(*b.Listen, *b.Speak)
	case "POST /api/meeting/limit":
		var b struct{ Minutes int }
		if !decode(w, r, &b) {
			err = ErrInvalid
			break
		}
		v, err = s.Limit(b.Minutes)
	case "POST /api/meeting/leave":
		v, err = s.Leave()
	case "POST /api/meeting/wishes/handled":
		var b struct {
			ID    string
			Index json.RawMessage
		}
		if !decode(w, r, &b) || strings.TrimSpace(b.ID) == "" {
			err = ErrInvalid
			break
		}
		var index *int
		if b.Index != nil && (json.Unmarshal(b.Index, &index) != nil || index == nil) {
			err = ErrInvalid
			break
		}
		v, err = s.Handled(b.ID, index)
	default:
		err = ErrInvalid
	}
	if err != nil {
		status = 409
		if err == ErrInvalid || err == ErrBriefingLong || err == ErrLimitPassed {
			status = 400
		}
		if err == ErrUnsupported {
			status = 422
		}
		respond(w, status, map[string]string{"error": err.Error()})
		return
	}
	respond(w, status, map[string]Meeting{"meeting": v})
}
