package apierr

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Error struct {
	Status     int
	Body       map[string]any
	RetryAfter string
}

func (e *Error) Error() string {
	reason, _ := e.Body["reason"].(string)
	kind, _ := e.Body["error"].(string)
	return kind + " " + reason
}

func Upstream(err error) *Error {
	return &Error{Status: http.StatusBadGateway, Body: map[string]any{"error": "upstream", "message": err.Error()}}
}

func FromWrite(err error, onConstraint ...*Error) *Error {
	var own *Error
	switch {
	case errors.Is(err, db.ErrWriteTxBudget) || db.SQLiteCode(err) == db.SQLiteBusy:
		return &Error{Status: http.StatusServiceUnavailable, RetryAfter: "1",
			Body: map[string]any{"error": "unavailable", "reason": "db_busy", "retryable": true}}
	case errors.As(err, &own):
		return own
	case db.SQLiteCode(err) == db.SQLiteConstraint && len(onConstraint) > 0:
		return onConstraint[0]
	}
	return Upstream(err)
}

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (e *Error) Write(w http.ResponseWriter) {
	if e.RetryAfter != "" {
		w.Header().Set("Retry-After", e.RetryAfter)
	}
	JSON(w, e.Status, e.Body)
}
