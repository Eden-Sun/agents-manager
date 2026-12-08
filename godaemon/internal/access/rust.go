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

func RustState(upstream, uiToken string) func() bool {
	return (&stateCache{fetch: rustProbe(upstream, uiToken), ttl: stateTTL, now: time.Now}).get
}

func rustProbe(upstream, uiToken string) func() bool {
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
	fetch := func() bool {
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
		body := io.LimitReader(resp.Body, 1<<16)
		if resp.StatusCode == http.StatusServiceUnavailable {
			var starting struct {
				Error string `json:"error"`
			}
			return json.NewDecoder(body).Decode(&starting) == nil && starting.Error == "starting"
		}
		var state struct {
			Available bool `json:"available"`
		}
		err = json.NewDecoder(body).Decode(&state)
		return err == nil && resp.StatusCode == http.StatusOK && state.Available
	}
	return fetch
}

type stateCache struct {
	fetch func() bool
	ttl   time.Duration
	now   func() time.Time
	mu    sync.Mutex
	valid bool
	at    time.Time
	value bool
}

func (c *stateCache) get() bool {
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
