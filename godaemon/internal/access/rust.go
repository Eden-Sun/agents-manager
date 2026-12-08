package access

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	settingsPath = "/api/settings/external-access"
	stateTimeout = 2 * time.Second
	stateTTL     = time.Second
)

func RustState(upstream string, uiToken func() (string, error)) func() State {
	return (&stateCache{fetch: rustProbe(upstream, uiToken), ttl: stateTTL, now: time.Now}).get
}

func rustProbe(upstream string, uiToken func() (string, error)) func() State {
	u, err := url.Parse(upstream)
	if err != nil || !isLoopbackHost(u.Host) {
		return func() State { return Disabled }
	}
	target := strings.TrimSuffix(upstream, "/") + settingsPath
	client := &http.Client{
		Timeout:       stateTimeout,
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func() State {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return Disabled
		}
		tok, err := uiToken()
		if err != nil {
			return Disabled
		}
		req.Header.Set("X-AM-Token", tok)
		resp, err := client.Do(req)
		if err != nil {
			return Disabled
		}
		defer resp.Body.Close()
		body := io.LimitReader(resp.Body, 1<<16)
		if resp.StatusCode == http.StatusServiceUnavailable {
			var starting struct {
				Error string `json:"error"`
			}
			if json.NewDecoder(body).Decode(&starting) == nil && starting.Error == "starting" {
				return Deferred
			}
			return Disabled
		}
		var state struct {
			Available bool `json:"available"`
		}
		if json.NewDecoder(body).Decode(&state) == nil && resp.StatusCode == http.StatusOK && state.Available {
			return Enabled
		}
		return Disabled
	}
}

type stateCache struct {
	fetch func() State
	ttl   time.Duration
	now   func() time.Time
	mu    sync.Mutex
	valid bool
	at    time.Time
	value State
}

func (c *stateCache) get() State {
	c.mu.Lock()
	if c.valid && c.now().Sub(c.at) < c.ttl {
		v := c.value
		c.mu.Unlock()
		return v
	}
	c.mu.Unlock()
	at := c.now()
	v := c.fetch()
	c.mu.Lock()
	c.value, c.at, c.valid = v, at, true
	c.mu.Unlock()
	return v
}
