package runaux

import (
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const CacheTTL = 10 * time.Minute

type cacheEntry struct {
	at    ports.MonoTime
	value map[string]any
}

type ModelsCache struct {
	mu      sync.Mutex
	clock   ports.Clock
	entries map[string]cacheEntry
}

func NewModelsCache(clock ports.Clock) *ModelsCache {
	return &ModelsCache{clock: clock, entries: map[string]cacheEntry{}}
}

func (c *ModelsCache) Get(key string) (map[string]any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || c.clock.Since(e.at) >= CacheTTL {
		return nil, false
	}
	return e.value, true
}

func (c *ModelsCache) Put(key string, value map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cacheEntry{at: c.clock.MonoNow(), value: value}
}

func (c *ModelsCache) Evict() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if c.clock.Since(e.at) >= CacheTTL {
			delete(c.entries, k)
		}
	}
}

func (c *ModelsCache) ForgetHost(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if strings.HasPrefix(k, host+"/") {
			delete(c.entries, k)
		}
	}
}

func (c *ModelsCache) ForgetIdentity(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if parts := strings.SplitN(k, "/", 3); len(parts) == 3 && parts[2] == name {
			delete(c.entries, k)
		}
	}
}

func (c *ModelsCache) Keys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	return keys
}
