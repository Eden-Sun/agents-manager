package preview

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func upstreamErr(msg string) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}

func badErr(msg string) error {
	return &ports.LcError{Kind: ports.LcBad, Message: msg}
}

func notFoundErr(what string) error {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func conflictErr(reason string, body map[string]any) error {
	return ports.NewLcConflict(reason, body)
}
