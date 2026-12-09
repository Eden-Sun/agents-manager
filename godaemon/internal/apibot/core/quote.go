package core

type QuoteErrorKind int

const (
	QuoteUnapproved QuoteErrorKind = iota + 1
	QuoteInvalidRequest
	QuoteUntrustedUsage
)

type QuoteError struct {
	Kind QuoteErrorKind
}

func (e *QuoteError) Error() string {
	switch e.Kind {
	case QuoteUnapproved:
		return "unapproved pricing"
	case QuoteInvalidRequest:
		return "invalid request for quote"
	case QuoteUntrustedUsage:
		return "untrusted usage"
	default:
		return "quote error"
	}
}

func (e *QuoteError) Is(target error) bool {
	o, ok := target.(*QuoteError)
	return ok && e.Kind == o.Kind
}

type QuotedRequest interface {
	Hash() string
	Speed() string
	Model() string
}

type ReservationQuote struct {
	ReservedMicrousd int64
	PricingVersion   string
}

type UsageQuote struct {
	EstimatedMicrousd int64
	ActualSpeed       *string
}

type QuoteProvider interface {
	Reserve(request QuotedRequest) (ReservationQuote, error)
	Settle(request QuotedRequest, response Response) (UsageQuote, error)
}
