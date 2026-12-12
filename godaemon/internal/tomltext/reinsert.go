package tomltext

func Reinsert(old, from, group, child string, wanted func(parentID, id string) bool) (string, error) {
	base := endWithNewline(old)
	od, err := scan(base)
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
			if c.aot && c.name == joinKey([]string{group, child}) {
				out = append(out, c)
			}
		}
		return out
	}
	key := joinKey([]string{group})
	end := len(base)
	for _, t := range od.elems[key] {
		end = od.elemEnd(t)
	}
	var edits []edit
	for _, fp := range fd.elems[key] {
		pid, ok := id(fd, fp)
		if !ok {
			continue
		}
		op := byID(od, od.elems[key], pid)
		if op == nil {
			if wanted("", pid) {
				edits = append(edits, edit{end, end, fd.block(fp)})
			}
			continue
		}
		at := od.elemEnd(op)
		for _, fb := range nested(fd, fp) {
			bid, ok := id(fd, fb)
			if !ok || byID(od, nested(od, op), bid) != nil || !wanted(pid, bid) {
				continue
			}
			edits = append(edits, edit{at, at, fd.block(fb)})
		}
	}
	if len(edits) == 0 {
		return old, nil
	}
	return applyRaw(base, edits)
}
