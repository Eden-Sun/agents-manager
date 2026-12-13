package speech

import "net/http"

type Error struct {
	Status int
	Code   string
}

func (e Error) Error() string { return e.Code }

func (e Error) Body() map[string]string { return map[string]string{"error": e.Code, "reason": e.Code} }

var (
	ErrUserOnly     = Error{http.StatusForbidden, "user_only"}
	ErrDisabled     = Error{http.StatusServiceUnavailable, "speech_disabled"}
	ErrKey          = Error{http.StatusServiceUnavailable, "speech_key_unavailable"}
	ErrStorage      = Error{http.StatusServiceUnavailable, "speech_storage_unavailable"}
	ErrNotFound     = Error{http.StatusNotFound, "message_not_found"}
	ErrNotAssistant = Error{http.StatusBadRequest, "not_assistant_message"}
	ErrNothingToSay = Error{http.StatusUnprocessableEntity, "nothing_to_speak"}
	ErrTimeout      = Error{http.StatusGatewayTimeout, "speech_timeout"}
	ErrUpstream     = Error{http.StatusBadGateway, "speech_upstream_error"}
	ErrRateLimited  = Error{http.StatusTooManyRequests, "speech_rate_limited"}
	ErrNoCredits    = Error{http.StatusTooManyRequests, "speech_no_credits"}
)
