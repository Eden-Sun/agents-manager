package observewire

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func WithRemoteRollout(ta ports.TranscriptAccess, read RemoteRolloutFunc) ports.TranscriptAccess {
	t, ok := ta.(transcriptAccess)
	if !ok {
		return ta
	}
	t.remoteRollout = read
	return t
}
