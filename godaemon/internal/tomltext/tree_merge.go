package tomltext

import (
	"slices"
	"strings"
)

type Undone struct {
	Text  string
	Owned func(path []string) bool
}

type treeMerger struct {
	owned   func([]string) bool
	removed map[[2]string]*treeTable
	undone  *treeMerger
}

func MergeTree(old, next string, owned func(path []string) bool, undone *Undone) (string, error) {
	od, err := parseTree(old)
	if err != nil {
		return "", err
	}
	nd, err := parseTree(next)
	if err != nil {
		return "", err
	}
	m := &treeMerger{owned: owned}
	if undone != nil {
		from, err := parseTree(undone.Text)
		if err != nil {
			return "", err
		}
		m.removed, m.undone = from.identified(), &treeMerger{owned: undone.Owned}
	}
	m.table(od.root, nd.root, nil)
	return od.String(), nil
}

func (d *treeDoc) identified() map[[2]string]*treeTable {
	out := map[[2]string]*treeTable{}
	projects := d.root.slot("projects")
	if projects == nil {
		return out
	}
	for _, p := range projects.item.rows {
		if id, ok := p.str("id"); ok {
			out[[2]string{"projects", id}] = p
		}
		if bots := p.slot("bots"); bots != nil {
			for _, b := range bots.item.rows {
				if id, ok := b.str("id"); ok {
					out[[2]string{"bots", id}] = b
				}
			}
		}
	}
	return out
}

func (m *treeMerger) table(old, next *treeTable, path []string) {
	old.slots = slices.DeleteFunc(old.slots, func(s *treeSlot) bool {
		p := joinPath(path, s.key.name)
		if next.slot(s.key.name) != nil || !m.owned(p) {
			return false
		}
		if len(path) == 0 && s.item.tbl != nil && s.item.tbl.holdsUnowned(p, m.owned) {
			m.table(s.item.tbl, &treeTable{}, p)
			return false
		}
		return true
	})
	for _, n := range next.slots {
		p := joinPath(path, n.key.name)
		if o := old.slot(n.key.name); o != nil {
			m.item(o, n.item, p)
		} else if m.owned(p) {
			old.slots = append(old.slots, &treeSlot{key: treeKey{name: n.key.name, repr: n.key.repr}, item: m.inserted(n.item, p)})
		}
	}
}

func (t *treeTable) holdsUnowned(path []string, owned func([]string) bool) bool {
	return slices.ContainsFunc(t.slots, func(s *treeSlot) bool {
		p := joinPath(path, s.key.name)
		return !owned(p) || s.item.tbl != nil && s.item.tbl.holdsUnowned(p, owned)
	})
}

func (m *treeMerger) item(o *treeSlot, next treeItem, path []string) {
	switch {
	case o.item.tbl != nil && next.tbl != nil:
		m.table(o.item.tbl, next.tbl, path)
	case o.item.rows != nil && next.rows != nil:
		o.item.rows = m.rows(o.item.rows, next.rows, path)
	case !m.owned(path):
	case o.item.val != nil && next.val != nil:
		if !sameValue(o.item.val.text, next.val.text) {
			o.item.val.text = next.val.text
		}
	default:
		lead := o.key.pre
		o.item, o.key.pre, o.key.suf = m.inserted(next, path), nil, nil
		if lead == nil || !strings.Contains(*lead, "#") {
			return
		}
		if o.item.tbl != nil {
			o.item.tbl.pre = lead
		} else if o.item.rows != nil {
			o.item.rows[0].pre = lead
		}
	}
}

func (m *treeMerger) inserted(next treeItem, path []string) treeItem {
	if next.rows != nil {
		return treeItem{rows: m.rows(nil, next.rows, path)}
	}
	return next.unplaced()
}

func (m *treeMerger) rows(old, next []*treeTable, path []string) []*treeTable {
	kind := ""
	if slices.Equal(path, []string{"projects"}) {
		kind = "projects"
	} else if slices.Equal(path, []string{"projects", "bots"}) {
		kind = "bots"
	}
	used := make([]bool, len(old))
	out := make([]*treeTable, 0, len(next))
	for _, n := range next {
		if id, ok := n.str("id"); ok && !slices.ContainsFunc(old, func(t *treeTable) bool { have, ok := t.str("id"); return ok && have == id }) {
			if row := m.removed[[2]string{kind, id}]; row != nil {
				t := row.unplaced()
				m.undone.table(t, n, path)
				out = append(out, t)
				continue
			}
		}
		if i := matchRow(old, used, n); i >= 0 {
			used[i] = true
			m.table(old[i], n, path)
			out = append(out, old[i])
			continue
		}
		out = append(out, n.unplaced())
	}
	return out
}

func matchRow(old []*treeTable, used []bool, next *treeTable) int {
	for _, keys := range elementKeys {
		for i, t := range old {
			if !used[i] && !slices.ContainsFunc(keys, func(k string) bool {
				want, okWant := next.str(k)
				have, okHave := t.str(k)
				return !okWant || !okHave || want != have
			}) {
				return i
			}
		}
	}
	return -1
}

func (it treeItem) unplaced() treeItem {
	var out treeItem
	if it.val != nil {
		v := *it.val
		out.val = &v
	}
	if it.tbl != nil {
		out.tbl = it.tbl.unplaced()
	}
	for _, r := range it.rows {
		out.rows = append(out.rows, r.unplaced())
	}
	return out
}

func (t *treeTable) unplaced() *treeTable {
	out := &treeTable{implicit: t.implicit, dotted: t.dotted, pre: t.pre, suf: t.suf}
	for _, s := range t.slots {
		out.slots = append(out.slots, &treeSlot{key: s.key, item: s.item.unplaced()})
	}
	return out
}
