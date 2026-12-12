package shadow

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
)

type IDMap struct {
	mu    sync.Mutex
	toAct map[string]string
	toExp map[string]string
	fixed map[string]bool
}

func (m *IDMap) Fix(ids map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fixed == nil {
		m.fixed = make(map[string]bool, len(ids))
	}
	for id := range ids {
		m.fixed[id] = true
	}
}

func (m *IDMap) Learn(expected, actual []byte) {
	m.observe(expected, actual, true)
}

func (m *IDMap) observe(expected, actual []byte, pair bool) {
	var e, a any
	if json.Unmarshal(expected, &e) != nil || json.Unmarshal(actual, &a) != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fixed == nil {
		m.fixed = make(map[string]bool)
	}
	if m.toAct == nil {
		m.toAct = make(map[string]string)
		m.toExp = make(map[string]string)
	}
	m.walk(e, a, pair)
}

func (m *IDMap) walk(e, a any, pair bool) {
	switch ev := e.(type) {
	case map[string]any:
		av, ok := a.(map[string]any)
		if !ok {
			return
		}
		for k, v := range ev {
			if w, ok := av[k]; ok {
				m.walk(v, w, pair)
			}
		}
	case []any:
		av, ok := a.([]any)
		if !ok || len(av) != len(ev) {
			return
		}
		for i := range ev {
			m.walk(ev[i], av[i], pair)
		}
	case string:
		as, ok := a.(string)
		if !ok || !isULIDString(ev) || !isULIDString(as) || m.fixed[ev] || m.fixed[as] {
			return
		}
		if as == ev {
			if m.toAct[ev] == "" && m.toExp[as] == "" {
				m.fixed[ev] = true
			}
			return
		}
		if !pair || m.toAct[ev] != "" {
			return
		}
		if _, seen := m.toExp[as]; seen {
			return
		}
		m.toAct[ev] = as
		m.toExp[as] = ev
	}
}

func (m *IDMap) Forward(s string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return replaceIDs(s, m.toAct)
}

func (m *IDMap) Reverse() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.toExp))
	for k, v := range m.toExp {
		out[k] = v
	}
	return out
}

func replaceIDs(s string, ids map[string]string) string {
	if len(ids) == 0 || len(s) < 26 {
		return s
	}
	keys := make([]string, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		pairs = append(pairs, k, ids[k])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}
