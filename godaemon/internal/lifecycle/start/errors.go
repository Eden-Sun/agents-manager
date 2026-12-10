package start

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func bad(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: message}
}

func up(err error) *ports.LcError { return upstream(err.Error()) }

func conflict(reason string, extra map[string]any) *ports.LcError {
	return ports.NewLcConflict(reason, extra)
}

func hostSuperseded(botID ports.BotID, host string) *ports.LcError {
	return conflict("host_superseded", map[string]any{"bot_id": botID, "host": host})
}

func cannotResume(botID ports.BotID, why string) *ports.LcError {
	return conflict("cannot_resume", map[string]any{"bot_id": botID, "resumed": false, "resume_reason": why})
}

func notIdle(botID ports.BotID, busy string) *ports.LcError {
	return conflict("not_idle", map[string]any{"bot_id": botID, "busy": busy})
}
