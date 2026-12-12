package tools

const (
	museVersionEnv    = "MUSE_NO_AUTO_UPDATE=1"
	museLoginCommand  = museVersionEnv + " muse login"
	museLogoutCommand = museVersionEnv + " muse logout"
)

var museLoginStatusArgs = []string{"usage", "--json"}

var ReadMuseLogin func(text string) (loggedIn, known bool)
