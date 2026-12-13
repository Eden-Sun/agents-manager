package contract

var goOnlyRoutes = map[string]bool{
	"GET /api/gemini-api/settings": true,
	"PUT /api/gemini-api/settings": true,
	"GET /api/muse-api/settings":   true,
	"PUT /api/muse-api/settings":   true,
}
