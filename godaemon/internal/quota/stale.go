package quota

import "errors"

var ErrStaleFence = errors.New("host reconnected or reconfigured during the quota probe; stale result discarded")

type StaleFenceError struct {
	Host string
}

func (e StaleFenceError) Error() string {
	return "host `" + e.Host + "` was reconnected/reconfigured during the quota probe; stale reading discarded"
}

func (e StaleFenceError) Unwrap() error { return ErrStaleFence }
