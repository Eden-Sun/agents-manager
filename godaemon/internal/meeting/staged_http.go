package meeting

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

const (
	slidesRoute     = "/api/meeting/staged-slides"
	slideUploadTime = 5 * time.Minute
)

var slideStatus = map[error]int{
	ErrNotEntry: 403, errSlideDisabled: 403, errSlideLarge: 413, errSlideOther: 409, errSlideProject: 409, errSlideNone: 404, errSlideChanged: 409,
	errSlideType: 400, errSlideDecode: 400, errSlidePassword: 400, errSlidePDF: 400, errSlidePages: 400,
}

func refuseSlides(w http.ResponseWriter, err error) {
	status, known := slideStatus[err]
	if !known {
		slog.Warn("meeting: a staged slide request failed", "error", err)
		status, err = 500, errors.New("slides_failed")
	}
	body := map[string]string{"error": err.Error()}
	if message := messages[err.Error()]; message != "" {
		body["message"] = message
	}
	respond(w, status, body)
}

func (s *Service) serveSlides(w http.ResponseWriter, r *http.Request, bot string, machine bool) bool {
	switch r.Pattern {
	case "PUT /api/bots/{id}/meeting/slides":
		if !machine {
			respond(w, 403, map[string]string{"error": "forbidden"})
			return true
		}
		if _, _, err := s.mayStage(r.Context(), bot); err != nil {
			refuseSlides(w, err)
			return true
		}
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(slideUploadTime))
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSlideBytes))
		_ = rc.SetReadDeadline(time.Time{})
		if err != nil {
			if large := new(http.MaxBytesError); errors.As(err, &large) {
				refuseSlides(w, errSlideLarge)
			} else {
				respond(w, 400, map[string]string{"error": "upload_incomplete"})
			}
			return true
		}
		v, err := s.stageSlides(r.Context(), bot, r.Header.Get("X-Slide-Filename"), r.Header.Get("Content-Type"), data)
		if err != nil {
			refuseSlides(w, err)
			return true
		}
		respond(w, 200, map[string]StagedSlides{"staged": v})
	case "GET " + slidesRoute:
		respond(w, 200, map[string]*StagedSlides{"staged": s.stagedSlides()})
	case "GET " + slidesRoute + "/file":
		v, f, err := s.openSlides(r.Context(), r.URL.Query().Get("id"))
		if err != nil {
			refuseSlides(w, err)
			return true
		}
		defer f.Close()
		w.Header().Set("Content-Type", v.ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(v.SizeBytes))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.Copy(w, f)
	case "DELETE " + slidesRoute:
		respond(w, 200, map[string]bool{"removed": s.removeSlides()})
	default:
		return false
	}
	return true
}
