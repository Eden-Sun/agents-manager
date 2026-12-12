package tomltext

import (
	"slices"
	"strings"
)

type pnode struct {
	kids  []*pnode
	idx   map[string]*pnode
	key   string
	tbl   *table
	aot   bool
	elems []*pnode
}

func newPnode(key string) *pnode {
	return &pnode{key: key, idx: map[string]*pnode{}}
}

func (n *pnode) child(key string) *pnode {
	if c, ok := n.idx[key]; ok {
		return c
	}
	c := newPnode(key)
	n.kids = append(n.kids, c)
	n.idx[key] = c
	return c
}

func (d *doc) tree() *pnode {
	root := newPnode("")
	elems := map[*table]*pnode{}
	for _, t := range d.tables[1:] {
		base, keys := root, t.keys
		if p := t.parent; p != nil && elems[p] != nil && len(t.keys) > len(p.keys) && slices.Equal(t.keys[:len(p.keys)], p.keys) {
			base, keys = elems[p], t.keys[len(p.keys):]
		} else if p != nil {
			continue
		}
		parent := base
		for _, k := range keys[:len(keys)-1] {
			parent = parent.child(k)
		}
		last := keys[len(keys)-1]
		if c, ok := parent.idx[last]; ok && !t.aot {
			parent.kids = slices.DeleteFunc(parent.kids, func(k *pnode) bool { return k == c })
			parent.kids = append(parent.kids, c)
		}
		n := parent.child(last)
		if t.aot {
			n.aot = true
			e := newPnode("")
			e.tbl = t
			n.elems = append(n.elems, e)
			elems[t] = e
			continue
		}
		n.tbl = t
	}
	return root
}

type placement struct {
	anchor *table
	nt     *table
	head   bool
}

type placer struct {
	od, nd *doc
	owned  func(string) bool
	last   *table
	out    []placement
	err    error
}

func placements(od, nd *doc, owned func(string) bool) ([]placement, error) {
	p := &placer{od: od, nd: nd, owned: owned}
	p.visit(od.tree(), nd.tree(), nil)
	return p.out, p.err
}

func (p *placer) visit(o, w *pnode, path []string) {
	name := strings.Join(path, ".")
	switch {
	case o != nil && o.aot:
		if w != nil && !w.aot {
			p.err = ErrUnsupported
		}
		for _, e := range o.elems {
			p.last = e.tbl
			for _, k := range e.kids {
				p.visit(k, nil, nil)
			}
		}
		return
	case o != nil && o.tbl != nil:
		p.last = o.tbl
	case w != nil && w.tbl != nil && !w.aot && p.od.find(w.tbl.name) == nil && p.owned(name):
		if o == nil || len(w.tbl.entries) > 0 {
			p.out = append(p.out, placement{anchor: p.last, nt: w.tbl, head: o != nil})
		}
	}
	if w != nil && w.aot {
		if o != nil {
			p.err = ErrUnsupported
			return
		}
		if _, wasEntry := p.od.tables[0].lookup(name); p.owned(name) && !wasEntry {
			for _, e := range w.elems {
				p.out = append(p.out, placement{anchor: p.last, nt: e.tbl})
			}
		}
		return
	}
	if o != nil {
		for _, k := range o.kids {
			var wk *pnode
			if w != nil {
				wk = w.idx[k.key]
			}
			kp := append(slices.Clip(path), k.key)
			if wk != nil || w == nil || !p.owned(strings.Join(kp, ".")) || k.tbl != nil && k.tbl.holdsUnowned(p.owned) {
				p.visit(k, wk, kp)
			}
		}
	}
	if w != nil {
		for _, k := range w.kids {
			if o == nil || o.idx[k.key] == nil {
				p.visit(nil, k, append(slices.Clip(path), k.key))
			}
		}
	}
}

func placeEdit(od, nd *doc, pl placement) edit {
	at := od.tables[0].bodyEnd
	if pl.anchor != nil {
		at = pl.anchor.bodyEnd
	}
	text := nd.block(pl.nt)
	if pl.head {
		text = nd.src[pl.nt.headerStart:nd.elemEnd(pl.nt)]
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
	}
	return edit{at, at, insertionFor(od.src, at, text)}
}
