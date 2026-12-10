package tomltext

func Reinsert(old, from, group, child string, wanted func(parentID, id string) bool) (string, error) {
	od, err := scan(old)
	if err != nil {
		return "", err
	}
	fd, err := scan(from)
	if err != nil {
		return "", err
	}
	id := func(d *doc, t *table) (string, bool) {
		v, ok := fieldValues(d.src, t, []string{"id"})
		if !ok {
			return "", false
		}
		return v[0], true
	}
	byID := func(d *doc, elems []*table, want string) *table {
		for _, t := range elems {
			if have, ok := id(d, t); ok && have == want {
				return t
			}
		}
		return nil
	}
	nested := func(d *doc, parent *table) []*table {
		var out []*table
		for _, c := range d.children(parent) {
			if c.aot && c.name == group+"."+child {
				out = append(out, c)
			}
		}
		return out
	}
	end := len(old)
	for _, t := range od.elems[group] {
		end = od.elemEnd(t)
	}
	var edits []edit
	for _, fp := range fd.elems[group] {
		pid, ok := id(fd, fp)
		if !ok {
			continue
		}
		op := byID(od, od.elems[group], pid)
		if op == nil {
			if wanted("", pid) {
				edits = append(edits, edit{end, end, insertionFor(old, end, fd.block(fp))})
			}
			continue
		}
		at := od.elemEnd(op)
		for _, fb := range nested(fd, fp) {
			bid, ok := id(fd, fb)
			if !ok || byID(od, nested(od, op), bid) != nil || !wanted(pid, bid) {
				continue
			}
			edits = append(edits, edit{at, at, insertionFor(old, at, fd.block(fb))})
		}
	}
	if len(edits) == 0 {
		return old, nil
	}
	return applyRaw(old, edits)
}
