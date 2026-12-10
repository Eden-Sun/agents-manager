package panelive

import (
	"sync"
	"time"
)

type Verdict int

const (
	Typeable Verdict = iota
	ReadOnly
	Agent
	Gone
)

const TTL = 3 * time.Second

type key struct{ host, pane string }

type entry struct {
	at      time.Time
	verdict Verdict
}

type Cache struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[key]entry
}

func New(now func() time.Time) *Cache {
	if now == nil {
		now = time.Now
	}
	return &Cache{now: now, m: map[key]entry{}}
}

func (c *Cache) FreshReadOnly(host, pane string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key{host, pane}]
	return ok && e.verdict == ReadOnly && c.now().Sub(e.at) < TTL
}

func (c *Cache) Record(host, pane string, v Verdict) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v == ReadOnly {
		c.m[key{host, pane}] = entry{c.now(), v}
		return
	}
	delete(c.m, key{host, pane})
}

func (c *Cache) Forget(host, pane string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, key{host, pane})
}

func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.m)
}
