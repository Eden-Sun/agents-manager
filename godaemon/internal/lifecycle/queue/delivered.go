package queue

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

type (
	DeliveredKind  = delivery.DeliveredKind
	Delivered      = delivery.Delivered
	DeliveryRecord = stop.DeliveryRecord
)

const (
	DeliveredNone = delivery.DeliveredNone
	Submitted     = delivery.Submitted
	Handed        = delivery.Handed
	NotAttempted  = delivery.NotAttempted
	Unproven      = delivery.Unproven
	Unverified    = delivery.Unverified
)
