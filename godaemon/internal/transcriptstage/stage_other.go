//go:build !unix

package transcriptstage

import "errors"

var errUnsupported = errors.New("private transcript staging is not supported on this platform")

func IsClaudeTranscript(string) bool { return false }

func StageFile(string, string, string) (Staged, error) { return Staged{}, errUnsupported }

func CopyDirPrivate(string, string) error { return errUnsupported }
