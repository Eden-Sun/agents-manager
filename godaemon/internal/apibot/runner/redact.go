package runner

import (
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func (h Halt) String() string {
	return fmt.Sprintf("Halt { kind: %d, other_len: %d }", h.Kind, len(h.Other))
}

func (h Halt) GoString() string { return "runner." + h.String() }

func (h Halt) LogValue() slog.Value { return slog.StringValue(h.String()) }

func (e RunError) String() string {
	return fmt.Sprintf("RunError { kind: %d, journal: %s, model_present: %t }", e.Kind, core.SafeLabel(string(e.Journal)), e.Model != nil)
}

func (e RunError) GoString() string { return "runner." + e.String() }

func (e RunError) LogValue() slog.Value { return slog.StringValue(e.String()) }

func (d SaveDiag) String() string {
	return fmt.Sprintf("SaveDiag { bot: %s, turn: %s, generation: %d, revision: %s, pending_before: %s, pending_after: %s, bytes: %s, limit: %s }",
		core.SafeLabel(d.BotID), core.SafeLabel(d.TurnID), d.Generation, optNum(d.Revision), optBool(d.PendingBefore), optBool(d.PendingAfter), optNum(d.Bytes), optNum(d.Limit))
}

func (d SaveDiag) GoString() string { return "runner." + d.String() }

func (d SaveDiag) LogValue() slog.Value { return slog.StringValue(d.String()) }

func (s StuckInfo) String() string {
	return fmt.Sprintf("StuckInfo { reason: %s, message_len: %d }", core.SafeLabel(s.Reason), len(s.Message))
}

func (s StuckInfo) GoString() string { return "runner." + s.String() }

func (s StuckInfo) LogValue() slog.Value { return slog.StringValue(s.String()) }

func (s StuckBotEntry) String() string {
	return fmt.Sprintf("StuckBotEntry { bot: %s, name_len: %d, reason: %s, message_len: %d }", core.SafeLabel(s.BotID), len(s.Name), core.SafeLabel(s.Reason), len(s.Message))
}

func (s StuckBotEntry) GoString() string { return "runner." + s.String() }

func (s StuckBotEntry) LogValue() slog.Value { return slog.StringValue(s.String()) }
