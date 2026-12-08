package queue

type DeliveredKind int

const (
	Submitted DeliveredKind = iota
	Handed
	NotAttempted
	Unproven
	Unverified
)

type Delivered struct {
	Kind   DeliveredKind
	Reason string
	Retry  bool
}

type DeliveryRecord struct {
	Stored     string
	Verified   bool
	AutoResend bool
}

func (d Delivered) Record() (DeliveryRecord, bool) {
	switch d.Kind {
	case Submitted:
		return DeliveryRecord{Stored: "ok", Verified: true}, true
	case Handed:
		return DeliveryRecord{Stored: "ok", AutoResend: true}, true
	case Unverified:
		return DeliveryRecord{Stored: "ok"}, true
	case Unproven:
		return DeliveryRecord{Stored: "unknown", AutoResend: true}, true
	case NotAttempted:
	}
	return DeliveryRecord{}, false
}
