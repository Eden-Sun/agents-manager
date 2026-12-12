package agycopy

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	ColumnsSQL   = "SELECT 'C', m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' AND upper(p.type) = 'BLOB';"
	WorkspaceSQL = "SELECT 'M', hex(data) FROM trajectory_metadata_blob LIMIT 1;"
)

type Pattern struct {
	From []byte
	To   []byte
}

type Column struct {
	Table string
	Name  string
}

type Probe struct {
	Workspace *string
	Columns   []Column
}

func readVarint(b []byte, i *int) (uint64, bool) {
	var v uint64
	for shift := 0; shift < 64; shift += 7 {
		if *i >= len(b) {
			return 0, false
		}
		x := b[*i]
		*i++
		v |= uint64(x&0x7f) << shift
		if x&0x80 == 0 {
			return v, true
		}
	}
	return 0, false
}

func readField(b []byte, i *int) (wire uint64, payload []byte, ok bool) {
	key, ok := readVarint(b, i)
	if !ok || key>>3 == 0 {
		return 0, nil, false
	}
	n := uint64(0)
	switch key & 7 {
	case 0:
		_, ok := readVarint(b, i)
		return 0, nil, ok
	case 1:
		n = 8
	case 5:
		n = 4
	case 2:
		if n, ok = readVarint(b, i); !ok {
			return 0, nil, false
		}
	default:
		return 0, nil, false
	}
	if n > uint64(len(b)-*i) {
		return 0, nil, false
	}
	payload = b[*i : *i+int(n)]
	*i += int(n)
	return key & 7, payload, true
}

func isNameByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-'
}

func matchAt(p []byte, i int, pats []Pattern) *Pattern {
	for k := range pats {
		from := pats[k].From
		if !bytes.HasPrefix(p[i:], from) {
			continue
		}
		if end := i + len(from); end < len(p) && isNameByte(p[end]) {
			continue
		}
		return &pats[k]
	}
	return nil
}

func contains(p []byte, pats []Pattern) bool {
	for _, pat := range pats {
		if bytes.Contains(p, pat.From) {
			return true
		}
	}
	return false
}

func replaceBytes(p []byte, pats []Pattern) []byte {
	out := make([]byte, 0, len(p))
	for i := 0; i < len(p); {
		if pat := matchAt(p, i, pats); pat != nil {
			out = append(out, pat.To...)
			i += len(pat.From)
			continue
		}
		out = append(out, p[i])
		i++
	}
	return out
}

func rewriteMessage(b []byte, pats []Pattern) ([]byte, bool) {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		start := i
		wire, payload, ok := readField(b, &i)
		if !ok {
			return nil, false
		}
		if wire == 2 && contains(payload, pats) {
			next, ok := rewriteMessage(payload, pats)
			if !ok {
				next = replaceBytes(payload, pats)
			}
			keyEnd := start
			_, _ = readVarint(b, &keyEnd)
			out = append(out, b[start:keyEnd]...)
			out = binary.AppendUvarint(out, uint64(len(next)))
			out = append(out, next...)
			continue
		}
		out = append(out, b[start:i]...)
	}
	return out, true
}

func percentEncode(path string) string {
	var out strings.Builder
	for i := 0; i < len(path); i++ {
		if c := path[i]; isNameByte(c) || c == '/' || c == '~' {
			out.WriteByte(c)
		} else {
			fmt.Fprintf(&out, "%%%02X", c)
		}
	}
	return out.String()
}

func hexByte(s string) (byte, bool) {
	s = strings.TrimPrefix(s, "+")
	n, err := strconv.ParseUint(s, 16, 8)
	return byte(n), err == nil
}

func percentDecode(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] != '%' {
			out = append(out, s[i])
			i++
			continue
		}
		if i+3 > len(s) {
			return "", false
		}
		c, ok := hexByte(s[i+1 : i+3])
		if !ok {
			return "", false
		}
		out = append(out, c)
		i += 3
	}
	return string(out), utf8.Valid(out)
}

func Patterns(from, to string) []Pattern {
	from = strings.TrimRight(strings.TrimSpace(from), "/")
	to = strings.TrimRight(strings.TrimSpace(to), "/")
	if !strings.HasPrefix(from, "/") || !strings.HasPrefix(to, "/") || from == to {
		return nil
	}
	pats := []Pattern{{From: []byte(from), To: []byte(to)}}
	if ef, et := percentEncode(from), percentEncode(to); ef != from || et != to {
		pats = append(pats, Pattern{From: []byte(ef), To: []byte(et)})
	}
	return pats
}

func WorkspaceOf(meta []byte) (string, bool) { return walkWorkspace(meta, 0) }

func walkWorkspace(b []byte, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	for i := 0; i < len(b); {
		wire, payload, ok := readField(b, &i)
		if !ok {
			return "", false
		}
		if wire != 2 {
			continue
		}
		if utf8.Valid(payload) {
			if path, ok := strings.CutPrefix(string(payload), "file://"); ok && strings.HasPrefix(path, "/") {
				return percentDecode(path)
			}
		}
		if found, ok := walkWorkspace(payload, depth+1); ok {
			return found, true
		}
	}
	return "", false
}

func Rewrite(blob []byte, pats []Pattern) ([]byte, bool) {
	if len(pats) == 0 || !contains(blob, pats) {
		return nil, false
	}
	out, ok := rewriteMessage(blob, pats)
	if !ok || bytes.Equal(out, blob) {
		return nil, false
	}
	return out, true
}

func Hex(b []byte) string { return strings.ToUpper(hex.EncodeToString(b)) }

func Unhex(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if len(s)%2 != 0 {
		return nil, false
	}
	if out, err := hex.DecodeString(s); err == nil {
		return out, true
	}
	out := make([]byte, 0, len(s)/2)
	for i := 0; i < len(s); i += 2 {
		c, ok := hexByte(s[i : i+2])
		if !ok {
			return nil, false
		}
		out = append(out, c)
	}
	return out, true
}

func identOK(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '.' || c == '-' || !isNameByte(c) {
			return false
		}
	}
	return s != ""
}

func (p Probe) HasWorkspaceBlob() bool {
	for _, c := range p.Columns {
		if c.Table == "trajectory_metadata_blob" && c.Name == "data" {
			return true
		}
	}
	return false
}

func trimmedLines(out string) []string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	return lines
}

func ParseProbe(out string) Probe {
	var probe Probe
	for _, line := range trimmedLines(out) {
		parts := strings.Split(line, "|")
		switch {
		case parts[0] == "M" && len(parts) == 2:
			probe.Workspace = nil
			if meta, ok := Unhex(parts[1]); ok {
				if path, ok := WorkspaceOf(meta); ok {
					probe.Workspace = &path
				}
			}
		case parts[0] == "C" && len(parts) >= 3 && identOK(parts[1]) && identOK(parts[2]):
			probe.Columns = append(probe.Columns, Column{Table: parts[1], Name: parts[2]})
		}
	}
	return probe
}

func CellsSQL(columns []Column, pats []Pattern) (string, bool) {
	if len(columns) == 0 || len(pats) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(columns))
	for _, col := range columns {
		conds := make([]string, 0, len(pats))
		for _, pat := range pats {
			conds = append(conds, fmt.Sprintf(`instr("%s", X'%s') > 0`, col.Name, Hex(pat.From)))
		}
		parts = append(parts, fmt.Sprintf(`SELECT '%[1]s', '%[2]s', rowid, hex("%[2]s") FROM "%[1]s" WHERE typeof("%[2]s") = 'blob' AND (%[3]s)`,
			col.Table, col.Name, strings.Join(conds, " OR ")))
	}
	return strings.Join(parts, " UNION ALL ") + ";", true
}

func UpdateSQL(cells string, pats []Pattern) (string, int) {
	var sql strings.Builder
	sql.WriteString("BEGIN;\n")
	n := 0
	for _, line := range trimmedLines(cells) {
		parts := strings.SplitN(line, "|", 4)
		if len(parts) != 4 || !identOK(parts[0]) || !identOK(parts[1]) {
			continue
		}
		if _, err := strconv.ParseInt(parts[2], 10, 64); err != nil {
			continue
		}
		blob, ok := Unhex(parts[3])
		if !ok {
			continue
		}
		next, ok := Rewrite(blob, pats)
		if !ok {
			continue
		}
		fmt.Fprintf(&sql, "UPDATE \"%s\" SET \"%s\" = X'%s' WHERE rowid = %s;\n", parts[0], parts[1], Hex(next), parts[2])
		n++
	}
	if n == 0 {
		return "", 0
	}
	sql.WriteString("COMMIT;\n")
	return sql.String(), n
}
