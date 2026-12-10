package outbox

import "errors"

var (
	ErrShareNotFound    = errors.New("share outbox file not found")
	ErrShareUnavailable = errors.New("share outbox file unavailable")
	ErrShareTooLarge    = errors.New("share outbox file too large")
)

type ShareFileRead struct {
	Name    string
	Data    []byte
	Ino     uint64
	MtimeNS int64
	CtimeNS int64
}
