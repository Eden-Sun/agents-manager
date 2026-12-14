package contract

var goOnlyRoutes = map[string]bool{
	"GET /api/gemini-api/settings":                  true,
	"PUT /api/gemini-api/settings":                  true,
	"GET /api/gemini-api/balance":                   true,
	"PUT /api/gemini-api/balance-anchor":            true,
	"GET /api/muse-api/settings":                    true,
	"PUT /api/muse-api/settings":                    true,
	"GET /api/bots/{}/answer-prompt":                true,
	"POST /api/bots/{}/answer-prompt":               true,
	"GET /api/bots/{id}/answer-prompt":              true,
	"POST /api/bots/{id}/answer-prompt":             true,
	"POST /api/turns/{}/send-now":                   true,
	"POST /api/turns/{id}/send-now":                 true,
	"POST /api/messages/{id}/speech":                true,
	"GET /api/voice-output/settings":                true,
	"PUT /api/voice-output/settings":                true,
	"POST /api/meta-proxy/v1/messages":              true,
	"POST /api/meta-proxy/v1/messages/count_tokens": true,
	"GET /api/bots/{}/voice/live":                   true,
	"GET /api/bots/{id}/voice/live":                 true,
}
