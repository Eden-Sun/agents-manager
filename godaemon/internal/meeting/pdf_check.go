package meeting

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"
	"strconv"
)

const (
	maxInflated = 64 << 20
)

var (
	pdfObject  = regexp.MustCompile(`(\d+)[\x00\t\n\f\r ]+\d+[\x00\t\n\f\r ]+obj\b`)
	pdfStream  = regexp.MustCompile(`>>[\x00\t\n\f\r ]*stream\r?\n`)
	pdfEncrypt = regexp.MustCompile(`/Encrypt[\x00\t\n\f\r </0-9\[]`)
	pdfXRef    = regexp.MustCompile(`/Type\s*/XRef\b`)
	pdfObjStm  = regexp.MustCompile(`/Type\s*/ObjStm\b`)
	pdfRoot    = regexp.MustCompile(`/Root\s+(\d+)\s+\d+\s+R\b`)
	pdfPages   = regexp.MustCompile(`/Pages\s+(\d+)\s+\d+\s+R\b`)
	pdfCount   = regexp.MustCompile(`/Count\s+(\d+)`)
	pdfN       = regexp.MustCompile(`/N\s+(\d+)`)
	pdfFirst   = regexp.MustCompile(`/First\s+(\d+)`)
	pdfFlate   = regexp.MustCompile(`/FlateDecode\b`)
)

type pdfDoc struct {
	objects   map[int][]byte
	root      int
	encrypted bool
	inflated  int
}

func pdfPageCount(data []byte) (int, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return 0, errSlideType
	}
	d := &pdfDoc{objects: map[int][]byte{}}
	for pos := 0; pos < len(data); {
		segment, stream, next := data[pos:], []byte(nil), len(data)
		if m := pdfStream.FindIndex(data[pos:]); m != nil {
			segment = data[pos : pos+m[0]+2]
			body := data[pos+m[1]:]
			end := bytes.Index(body, []byte("endstream"))
			if end < 0 {
				end = len(body)
			}
			stream, next = body[:end], pos+m[1]+end+len("endstream")
		}
		d.segment(segment, stream)
		pos = next
	}
	if d.encrypted {
		return 0, errSlidePassword
	}
	pages, ok := d.number(pdfPages, d.objects[d.root])
	if !ok {
		return 0, errSlidePDF
	}
	count, ok := d.number(pdfCount, d.objects[pages])
	switch {
	case !ok || count < 1:
		return 0, errSlidePDF
	case count > maxSlidePages:
		return 0, errSlidePages
	}
	return count, nil
}

func (d *pdfDoc) number(re *regexp.Regexp, in []byte) (int, bool) {
	m := re.FindSubmatch(in)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(string(m[1]))
	return n, err == nil
}

func (d *pdfDoc) trailer(dict []byte) {
	if pdfEncrypt.Match(dict) {
		d.encrypted = true
	}
	if root, ok := d.number(pdfRoot, dict); ok {
		d.root = root
	}
}

func (d *pdfDoc) segment(segment, stream []byte) {
	for i, part := range bytes.Split(segment, []byte("trailer")) {
		if i > 0 {
			dict, _, _ := bytes.Cut(part, []byte("startxref"))
			d.trailer(dict)
		}
	}
	found := pdfObject.FindAllSubmatchIndex(segment, -1)
	for i, m := range found {
		id, err := strconv.Atoi(string(segment[m[2]:m[3]]))
		if err != nil {
			continue
		}
		end := len(segment)
		if i+1 < len(found) {
			end = found[i+1][0]
		}
		body, _, closed := bytes.Cut(segment[m[1]:end], []byte("endobj"))
		d.objects[id] = body
		if closed || stream == nil || i != len(found)-1 {
			continue
		}
		if pdfXRef.Match(body) {
			d.trailer(body)
		}
		if pdfObjStm.Match(body) {
			d.objectStream(body, stream)
		}
	}
}

func (d *pdfDoc) objectStream(dict, stream []byte) {
	n, ok := d.number(pdfN, dict)
	first, ok2 := d.number(pdfFirst, dict)
	if !ok || !ok2 {
		return
	}
	if pdfFlate.Match(dict) {
		z, err := zlib.NewReader(bytes.NewReader(stream))
		if err != nil {
			return
		}
		defer z.Close()
		stream, err = io.ReadAll(io.LimitReader(z, int64(maxInflated-d.inflated)))
		if err != nil {
			return
		}
		d.inflated += len(stream)
	}
	if first < 0 || first > len(stream) {
		return
	}
	head := bytes.Fields(stream[:first])
	if n < 0 || n > len(head)/2 {
		return
	}
	for i := range n {
		id, err := strconv.Atoi(string(head[2*i]))
		from, err2 := strconv.Atoi(string(head[2*i+1]))
		to := len(stream) - first
		if i+1 < n {
			to, _ = strconv.Atoi(string(head[2*i+3]))
		}
		if err != nil || err2 != nil || from < 0 || from > to || to > len(stream)-first {
			return
		}
		d.objects[id] = stream[first+from : first+to]
	}
}
