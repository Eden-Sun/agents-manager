package meeting

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 262144))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func slidesQuery(r *http.Request) (string, int, bool) {
	q := r.URL.Query()
	deck := 0
	if q.Has("deck") {
		n, err := strconv.Atoi(q.Get("deck"))
		if err != nil || n < 0 {
			return "", 0, false
		}
		deck = n
	}
	return q.Get("meeting_id"), deck, true
}

func slidesRefused(w http.ResponseWriter, err error) bool {
	if err == ErrChanged || err == ErrDeckChanged {
		respond(w, http.StatusConflict, map[string]string{"error": err.Error(), "message": messages[err.Error()]})
		return true
	}
	return false
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	pattern := r.Pattern
	principal, _ := auth.FromContext(r.Context())
	bot := r.PathValue("id")
	machine := principal.Kind == auth.Bot
	if machine && principal.BotID != bot || pattern == "PUT /api/bots/{id}/meeting/upcoming" && !machine || pattern == "PUT /api/bots/{id}/meeting/upcoming/{meeting}" && machine {
		respond(w, 403, map[string]string{"error": "forbidden"})
		return
	}
	if s == nil {
		respond(w, 503, map[string]string{"error": "meeting_unavailable"})
		return
	}
	if s.serveSlides(w, r, bot, machine) {
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && bot == "" {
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
	case "GET /api/bots/{id}/meeting/upcoming", "PUT /api/bots/{id}/meeting/upcoming", "PUT /api/bots/{id}/meeting/upcoming/{meeting}":
		var data any
		data, err = s.upcoming(r, w, bot)
		if err == nil {
			respond(w, 200, data)
			return
		}
	case "POST /api/bots/{id}/meeting":
		var b struct {
			Link, Password string
			Upcoming       string `json:"upcoming_id"`
			Role           string `json:"role"`
			StartCalled    bool   `json:"start_called"`
		}
		if !decode(w, r, &b) {
			err = ErrInvalid
			break
		}
		if machine && (b.Role != "" || b.StartCalled) {
			respond(w, 403, map[string]string{"error": "forbidden"})
			return
		}
		status = http.StatusAccepted
		if machine && b.Upcoming == "" {
			err = errNotDue
			break
		}
		if !machine {
			b.Upcoming = ""
		}
		v, err = s.start(r.Context(), bot, b.Link, b.Password, b.Upcoming, b.Role, b.StartCalled)
	case "POST /api/bots/{id}/meeting/prepare":
		var b struct{ Open *bool }
		if !decode(w, r, &b) || b.Open == nil {
			err = ErrInvalid
			break
		}
		ready := false
		if *b.Open {
			ready, err = s.Prepare(r.Context(), r.PathValue("id"))
		} else {
			err = s.Discard(r.Context(), r.PathValue("id"))
		}
		if err == nil {
			respond(w, status, map[string]bool{"prepared": ready})
			return
		}
	case "POST /api/meeting/gates":
		var b struct {
			MeetingID string `json:"meeting_id"`
			Gate      uint64
			Listen    *bool
			Speak     *string
		}
		if !decode(w, r, &b) || b.Listen == nil || b.Speak == nil {
			err = ErrInvalid
			break
		}
		v, err = s.Gates(Press{b.MeetingID, b.Gate, *b.Listen, *b.Speak})
	case "POST /api/meeting/slides":
		if !s.cfg.Slides {
			respond(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		var body struct {
			Command string          `json:"command"`
			Label   string          `json:"label"`
			Page    json.RawMessage `json:"page"`
			Index   json.RawMessage `json:"index"`
			Mark    json.RawMessage `json:"mark"`
		}
		if !decode(w, r, &body) {
			err = ErrInvalid
			break
		}
		meetingID, deck, ok := slidesQuery(r)
		if !ok {
			err = ErrInvalid
			break
		}
		var result any
		var slideErr error
		if body.Command != "mark" {
			result, slideErr = s.Slides(r.Context(), body.Command, body.Label, meetingID, deck)
		} else if mark, valid := parseSlideMark(body.Page, body.Index, body.Mark); valid {
			result, slideErr = s.MarkSlide(r.Context(), meetingID, deck, mark)
		} else {
			slideErr = ErrInvalid
		}
		if slideErr != nil {
			if slidesRefused(w, slideErr) {
				return
			}
			err = slideErr
			break
		}
		respond(w, http.StatusOK, map[string]any{"result": result})
		return
	case "POST /api/meeting/slides/pages/begin":
		if !s.cfg.Slides {
			respond(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		meetingID, _, ok := slidesQuery(r)
		if !ok {
			err = ErrInvalid
			break
		}
		deck, slideErr := s.BeginSlidesPages(meetingID)
		if slideErr != nil {
			if slidesRefused(w, slideErr) {
				return
			}
			err = slideErr
			break
		}
		respond(w, http.StatusOK, map[string]any{"result": true, "deck": deck})
		return
	case "POST /api/meeting/slides/pages/finish":
		if !s.cfg.Slides {
			respond(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		meetingID, deck, ok := slidesQuery(r)
		if !ok {
			err = ErrInvalid
			break
		}
		count, slideErr := s.FinishSlidesPages(r.Context(), meetingID, deck)
		if slideErr != nil {
			if slidesRefused(w, slideErr) {
				return
			}
			err = slideErr
			break
		}
		respond(w, http.StatusOK, map[string]any{"pages": count})
		return
	case "POST /api/meeting/slides/pages/{n}":
		if !s.cfg.Slides {
			respond(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		meetingID, deck, ok := slidesQuery(r)
		if !ok {
			err = ErrInvalid
			break
		}
		body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSlidePageBytes+4096))
		n, convErr := strconv.Atoi(r.PathValue("n"))
		if readErr != nil || convErr != nil {
			err = ErrInvalid
			break
		}
		if slideErr := s.PutSlidesPage(n, body, meetingID, deck); slideErr != nil {
			if slidesRefused(w, slideErr) {
				return
			}
			err = slideErr
			break
		}
		respond(w, http.StatusOK, map[string]any{"result": true})
		return
	case "POST /api/meeting/presentation":
		var b struct {
			Action    string `json:"action"`
			QASeconds *int   `json:"qa_seconds"`
		}
		if !decode(w, r, &b) {
			err = ErrInvalid
			break
		}
		v, err = s.Presentation(b.Action, b.QASeconds)
	case "POST /api/meeting/repeat":
		var b struct {
			MeetingID string `json:"meeting_id"`
			Seq       uint64 `json:"seq"`
		}
		if !decode(w, r, &b) || b.MeetingID == "" || b.Seq == 0 {
			err = ErrInvalid
			break
		}
		v, err = s.Repeat(b.MeetingID, b.Seq)
	case "POST /api/meeting/leave":
		v, err = s.Leave()
	default:
		err = ErrInvalid
	}
	if err != nil {
		status = 409
		if err == errNotDue {
			status = 403
		}
		if err == ErrInvalid || err == ErrBadLink || err == ErrBadPassword {
			status = 400
		}
		if err == ErrUnsupported || err == ErrNotEntry {
			status = 422
		}
		body := map[string]any{"error": err.Error()}
		if message := messages[err.Error()]; message != "" {
			body["message"] = message
		}
		if err == ErrChanged {
			body["meeting"] = v
		}
		respond(w, status, body)
		return
	}
	respond(w, status, map[string]Meeting{"meeting": v})
}
