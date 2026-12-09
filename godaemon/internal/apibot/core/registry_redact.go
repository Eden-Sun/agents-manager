package core

import (
	"fmt"
	"log/slog"
)

func (o TurnOutcome) String() string {
	switch o.kind {
	case turnCompleted:
		return "TurnOutcome::Completed"
	case turnCancelled:
		return "TurnOutcome::Cancelled"
	case turnFailed:
		return fmt.Sprintf("TurnOutcome::Failed { reason_len: %d }", len(o.reason))
	default:
		return "TurnOutcome::Unknown"
	}
}

func (o TurnOutcome) GoString() string { return "core." + o.String() }

func (o TurnOutcome) LogValue() slog.Value { return slog.StringValue(o.String()) }

func (e RegistryError) String() string {
	switch e.kind {
	case errAlreadyRunning:
		return fmt.Sprintf("AlreadyRunning { existing_turn_id: %s }", SafeLabel(e.existingTurnID))
	case errNotFound:
		return "NotFound"
	case errTaskPanicked:
		return "TaskPanicked"
	case errChannelClosedEarly:
		return "ChannelClosedEarly"
	case errJoinFailed:
		return "JoinFailed"
	case errIdentityMismatch:
		return "IdentityMismatch"
	default:
		return "RegistryError::Unknown"
	}
}

func (e RegistryError) Error() string { return e.String() }

func (e RegistryError) GoString() string { return "core." + e.String() }

func (e RegistryError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (k RunTurnKey) String() string {
	return fmt.Sprintf("RunTurnKey { run_id: %s, turn_id: %s }", SafeLabel(k.RunID), SafeLabel(k.TurnID))
}

func (k RunTurnKey) GoString() string { return "core." + k.String() }

func (k RunTurnKey) LogValue() slog.Value { return slog.StringValue(k.String()) }

func (s RunStopJoin) String() string {
	switch s.kind {
	case stopNoLiveRunner:
		return "RunStopJoin::NoLiveRunner"
	case stopJoined:
		return fmt.Sprintf("RunStopJoin::Joined { turn_id: %s, outcome: %s }", SafeLabel(s.turnID), s.outcome.String())
	default:
		return "RunStopJoin::Unknown"
	}
}

func (s RunStopJoin) GoString() string { return "core." + s.String() }

func (s RunStopJoin) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (t RunTicket) String() string { return "RunTicket { .. }" }

func (t RunTicket) GoString() string { return "core." + t.String() }

func (t RunTicket) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (r APIBotRegistry) String() string {
	return fmt.Sprintf("APIBotRegistry { slots: %d }", r.slotCount())
}

func (r APIBotRegistry) GoString() string { return "core." + r.String() }

func (r APIBotRegistry) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (r APIBotRegistry) slotCount() int {
	r.state.mu.Lock()
	defer r.state.mu.Unlock()
	return len(r.state.slots)
}
