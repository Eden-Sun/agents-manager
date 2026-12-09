package hookrecv

import "crypto/subtle"

type Route int

const (
	RouteReject Route = iota
	RouteStatusLine
	RouteStore
)

type BotAuth struct {
	Found   bool
	Kind    string
	Token   string
	Deleted bool
}

type Admission struct {
	Status int
	Error  string
	Route  Route
}

const (
	ErrUnknownOrBadToken = "unknown bot or bad token"
	ErrBotDeleted        = "bot deleted"
	ErrProviderMismatch  = "provider_mismatch"
)

func AdmitHook(bot BotAuth, presentedToken, urlProvider string, body HookBody) Admission {
	if !bot.Found || presentedToken == "" || subtle.ConstantTimeCompare([]byte(presentedToken), []byte(bot.Token)) != 1 {
		return Admission{Status: 401, Error: ErrUnknownOrBadToken, Route: RouteReject}
	}
	if bot.Deleted {
		return Admission{Status: 410, Error: ErrBotDeleted, Route: RouteReject}
	}
	provider := urlProvider
	if body.Provider != "" {
		provider = body.Provider
	}
	provider = asciiLower(provider)
	if !ProviderMatchesKind(provider, bot.Kind) {
		return Admission{Status: 409, Error: ErrProviderMismatch, Route: RouteReject}
	}
	if Classify(provider, body.Payload).Type == StatusLine {
		return Admission{Status: 200, Route: RouteStatusLine}
	}
	return Admission{Status: 200, Route: RouteStore}
}

func PersistStatus(err error) int {
	if err != nil {
		return 503
	}
	return 200
}
