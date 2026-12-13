package contract

var goOnlyRoutes = map[string]bool{
	"GET /api/gemini-api/settings":   true,
	"PUT /api/gemini-api/settings":   true,
	"POST /api/messages/{id}/speech": true,
	"GET /api/voice-output/settings": true,
	"PUT /api/voice-output/settings": true,
}
