package baseline

import (
	"strings"
	"sync"
	"time"
)

type ViewAction struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	Command *string `json:"command,omitempty"`
	Reason  string  `json:"reason,omitempty"`
}

func viewAction(a FixAction) ViewAction {
	kind := "manual"
	switch a.Action {
	case MergeKey, WriteFile:
		kind = "write"
	case InstallTool:
		kind = "install"
	}
	return ViewAction{ID: a.ID, Kind: kind, Command: a.Command, Reason: a.Reason}
}

type View struct {
	OS        *string      `json:"os"`
	Issues    *[]Issue     `json:"issues"`
	CheckedAt string       `json:"checked_at"`
	FailedAt  *string      `json:"failed_at"`
	Error     *string      `json:"error"`
	Stale     bool         `json:"stale"`
	Fixable   []string     `json:"fixable"`
	Actions   []ViewAction `json:"actions"`
}

func (r Report) View(now time.Time) View {
	r = r.Snapshot(now)
	v := View{OS: r.OS, CheckedAt: r.CheckedAt, FailedAt: r.FailedAt, Error: r.Error, Stale: r.Stale, Fixable: []string{}, Actions: []ViewAction{}}
	if !r.IssuesKnown {
		return v
	}
	issues := append([]Issue{}, r.Issues...)
	v.Issues = &issues
	m, err := Shipped()
	if err != nil {
		return v
	}
	values, err := ShippedValues()
	if err != nil {
		return v
	}
	p := BuildOn(m, values, issues, r.OS)
	v.Fixable = p.Fixable()
	for _, a := range p.Actions {
		v.Actions = append(v.Actions, viewAction(a))
	}
	return v
}

type Cache struct {
	mu sync.Mutex
	m  map[string]Report
}

func NewCache() *Cache { return &Cache{m: map[string]Report{}} }

func (c *Cache) Get(host string) (Report, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[host]
	return r, ok
}

func (c *Cache) Put(host string, r Report) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[host] = r
}

func (c *Cache) Forget(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, host)
}

func (c *Cache) View(host string, now time.Time) (View, bool) {
	r, ok := c.Get(host)
	if !ok {
		return View{}, false
	}
	return r.View(now), true
}

func (c *Cache) NoteFailure(host string, err error, at string) {
	first, _, _ := strings.Cut(err.Error(), "\n")
	runes := []rune(strings.TrimSuffix(first, "\r"))
	if len(runes) > 200 {
		runes = runes[:200]
	}
	msg := string(runes)
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[host]
	if !ok {
		return
	}
	r.FailedAt, r.Error = &at, &msg
	c.m[host] = r
}
