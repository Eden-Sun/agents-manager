package access

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	settingsPath = "/api/settings/external-access"
	stateTimeout = 2 * time.Second
)

func RustState(upstream, uiToken string) func() bool {
	u, err := url.Parse(upstream)
	if err != nil || !isLoopbackHost(u.Host) {
		return func() bool { return false }
	}
	target := strings.TrimSuffix(upstream, "/") + settingsPath
	client := &http.Client{
		Timeout:       stateTimeout,
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func() bool {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return false
		}
		req.Header.Set("X-AM-Token", uiToken)
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var state struct {
			Available bool `json:"available"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&state)
		return err == nil && resp.StatusCode == http.StatusOK && state.Available
	}
}
