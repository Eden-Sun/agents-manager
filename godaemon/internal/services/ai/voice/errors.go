package voice

import "net/http"

type Error struct {
	Status int
	Code   string
	Detail string
}

func (e Error) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

func (e Error) Body() map[string]string {
	body := map[string]string{"error": e.Code, "reason": e.Code}
	if e.Detail != "" {
		body["detail"] = e.Detail
	}
	return body
}

const ErrAllProvidersFailedCode = "transcription_all_providers_failed"

func BothFailed(primary Error, backup Error) Error {
	return Error{
		Status: primary.Status,
		Code:   ErrAllProvidersFailedCode,
		Detail: primary.Code + "；" + backup.Code,
	}
}

var (
	ErrInvalidUpload    = Error{Status: http.StatusBadRequest, Code: "invalid_voice_upload"}
	ErrInvalidRequestID = Error{Status: http.StatusBadRequest, Code: "invalid_request_id"}
	ErrAudioTooLarge    = Error{Status: http.StatusRequestEntityTooLarge, Code: "audio_too_large"}
	ErrUserOnly         = Error{Status: http.StatusForbidden, Code: "user_only"}
	ErrDisabled         = Error{Status: http.StatusServiceUnavailable, Code: "voice_disabled"}
	ErrBusy             = Error{Status: http.StatusConflict, Code: "voice_busy"}
	ErrInProgress       = Error{Status: http.StatusConflict, Code: "transcription_in_progress"}
	ErrIDConflict       = Error{Status: http.StatusConflict, Code: "request_id_conflict"}
	ErrUnconfirmed      = Error{Status: http.StatusConflict, Code: "transcription_unconfirmed"}
	ErrExpired          = Error{Status: http.StatusGone, Code: "transcription_expired"}
	ErrStorage          = Error{Status: http.StatusServiceUnavailable, Code: "voice_storage_unavailable"}
	ErrKey              = Error{Status: http.StatusServiceUnavailable, Code: "voice_key_unavailable"}
	ErrTimeout          = Error{Status: http.StatusGatewayTimeout, Code: "transcription_timeout"}
	ErrUpstream         = Error{Status: http.StatusBadGateway, Code: "transcription_upstream_error"}
	ErrRateLimited      = Error{Status: http.StatusTooManyRequests, Code: "transcription_rate_limited"}
	ErrNoCredits        = Error{Status: http.StatusTooManyRequests, Code: "transcription_no_credits"}
	ErrBotNotFound      = Error{Status: http.StatusNotFound, Code: "bot_not_found"}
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
		return Error{Status: http.StatusBadRequest, Code: "empty_audio"}
	case AudioTooLarge:
		return ErrAudioTooLarge
	case AudioUnsupported:
		return Error{Status: http.StatusUnsupportedMediaType, Code: "unsupported_audio_format"}
	case AudioTooLong:
		return Error{Status: http.StatusUnprocessableEntity, Code: "audio_too_long"}
	case AudioDurationUnverified:
		return Error{Status: http.StatusUnprocessableEntity, Code: "audio_duration_unverified"}
	case AudioInvalid:
	}
	return Error{Status: http.StatusBadRequest, Code: "invalid_audio"}
}

func (e AudioError) Error() string { return FromAudio(e).Code }
