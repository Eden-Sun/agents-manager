package preview

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func upstreamErr(msg string) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}
