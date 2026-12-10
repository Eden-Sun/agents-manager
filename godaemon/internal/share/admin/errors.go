package admin

import "errors"

var (
	ErrExists      = errors.New("folder already exists")
	ErrUntrusted   = errors.New("untrusted path or file")
	ErrNotFound    = errors.New("not found")
	ErrUnavailable = errors.New("remote service unavailable or timeout")

	ErrInboxFull        = errors.New("inbox is full")
	ErrInboxUnavailable = errors.New("inbox write unavailable")

	ErrFileNotFound    = errors.New("share file not found")
	ErrFileTooLarge    = errors.New("share file too large")
	ErrFileUnavailable = errors.New("share file unavailable")
	ErrFileBusy        = errors.New("share file busy")
)

type UnsafeError struct{ Why string }

func (e *UnsafeError) Error() string { return "unsafe folder: " + e.Why }

type OtherError struct{ Msg string }

func (e *OtherError) Error() string { return "other error: " + e.Msg }
