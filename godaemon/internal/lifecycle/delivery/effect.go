package delivery

import (
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type Effect int

const (
	NothingTyped Effect = iota
	TypedNotSent
	MaybeSent
)

type TypedError struct {
	Err     error
	Pressed bool
}

func (e *TypedError) Error() string { return e.Err.Error() }

func (e *TypedError) Unwrap() error { return e.Err }

func EffectOf(d Delivered, err error) Effect {
	var typed *TypedError
	afterTyping := errors.As(err, &typed)
	switch {
	case err != nil && (!herdr.NeverApplied(err) || afterTyping && typed.Pressed):
		return MaybeSent
	case afterTyping || err == nil && d.Kind == NotAttempted && d.InBox:
		return TypedNotSent
	case err != nil || d.Kind == NotAttempted:
		return NothingTyped
	}
	return MaybeSent
}
