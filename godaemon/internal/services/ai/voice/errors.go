package voice

import "net/http"

type Error struct {
	Status int
	Code   string
}

func (e Error) Error() string { return e.Code }

func (e Error) Body() map[string]string { return map[string]string{"error": e.Code, "reason": e.Code} }

var (
	ErrInvalidUpload    = Error{http.StatusBadRequest, "invalid_voice_upload"}
	ErrInvalidRequestID = Error{http.StatusBadRequest, "invalid_request_id"}
	ErrAudioTooLarge    = Error{http.StatusRequestEntityTooLarge, "audio_too_large"}
	ErrUserOnly         = Error{http.StatusForbidden, "user_only"}
	ErrDisabled         = Error{http.StatusServiceUnavailable, "voice_disabled"}
	ErrBusy             = Error{http.StatusConflict, "voice_busy"}
	ErrInProgress       = Error{http.StatusConflict, "transcription_in_progress"}
	ErrIDConflict       = Error{http.StatusConflict, "request_id_conflict"}
	ErrUnconfirmed      = Error{http.StatusConflict, "transcription_unconfirmed"}
	ErrExpired          = Error{http.StatusGone, "transcription_expired"}
	ErrStorage          = Error{http.StatusServiceUnavailable, "voice_storage_unavailable"}
	ErrKey              = Error{http.StatusServiceUnavailable, "voice_key_unavailable"}
	ErrTimeout          = Error{http.StatusGatewayTimeout, "transcription_timeout"}
	ErrUpstream         = Error{http.StatusBadGateway, "transcription_upstream_error"}
	ErrRateLimited      = Error{http.StatusTooManyRequests, "transcription_rate_limited"}
	ErrNoCredits        = Error{http.StatusTooManyRequests, "transcription_no_credits"}
	ErrBotNotFound      = Error{http.StatusNotFound, "bot_not_found"}
)

type AudioError int

const (
	AudioEmpty AudioError = iota
	AudioTooLarge
	AudioInvalid
	AudioUnsupported
	AudioTooLong
	AudioDurationUnverified
)

func FromAudio(e AudioError) Error {
	switch e {
	case AudioEmpty:
		return Error{http.StatusBadRequest, "empty_audio"}
	case AudioTooLarge:
		return ErrAudioTooLarge
	case AudioUnsupported:
		return Error{http.StatusUnsupportedMediaType, "unsupported_audio_format"}
	case AudioTooLong:
		return Error{http.StatusUnprocessableEntity, "audio_too_long"}
	case AudioDurationUnverified:
		return Error{http.StatusUnprocessableEntity, "audio_duration_unverified"}
	case AudioInvalid:
	}
	return Error{http.StatusBadRequest, "invalid_audio"}
}

func (e AudioError) Error() string { return FromAudio(e).Code }
