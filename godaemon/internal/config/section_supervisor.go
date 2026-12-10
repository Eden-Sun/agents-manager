package config

import "log/slog"

const (
	MinNotifyMaxAttempts       int64  = 1
	MinResponderMaxBackoffSecs uint64 = 10
)

type SupervisorCfg struct {
	NotifyIntervalSecs      uint64 `toml:"notify_interval_secs"`
	NotifyAckDeadlineSecs   uint64 `toml:"notify_ack_deadline_secs"`
	NotifyMaxAttempts       int64  `toml:"notify_max_attempts"`
	HostDisconnectedSecs    uint64 `toml:"host_disconnected_secs"`
	BotStoppedSecs          uint64 `toml:"bot_stopped_secs"`
	AssignmentStalledSecs   uint64 `toml:"assignment_stalled_secs"`
	AssignmentQueueWaitSecs uint64 `toml:"assignment_queue_wait_secs"`
	ResponderBatchSecs      uint64 `toml:"responder_batch_secs"`
	ResponderMaxBackoffSecs uint64 `toml:"responder_max_backoff_secs"`
}

func DefaultSupervisorCfg() SupervisorCfg {
	return SupervisorCfg{
		NotifyIntervalSecs:      600,
		NotifyAckDeadlineSecs:   1800,
		NotifyMaxAttempts:       5,
		HostDisconnectedSecs:    120,
		BotStoppedSecs:          300,
		AssignmentStalledSecs:   7200,
		AssignmentQueueWaitSecs: 1800,
		ResponderBatchSecs:      15,
		ResponderMaxBackoffSecs: 300,
	}
}

func (s *SupervisorCfg) clamp() {
	if s.NotifyMaxAttempts < MinNotifyMaxAttempts {
		slog.Warn("[supervisor] notify_max_attempts 太小，改用下限（0／負數＝沒有人會被叫醒）", "raw", s.NotifyMaxAttempts, "used", MinNotifyMaxAttempts)
		s.NotifyMaxAttempts = MinNotifyMaxAttempts
	}
	if s.ResponderMaxBackoffSecs < MinResponderMaxBackoffSecs {
		slog.Warn("[supervisor] responder_max_backoff_secs 太小，改用下限（低於一個 controller tick 觀測不到）", "raw", s.ResponderMaxBackoffSecs, "used", MinResponderMaxBackoffSecs)
		s.ResponderMaxBackoffSecs = MinResponderMaxBackoffSecs
	}
}
