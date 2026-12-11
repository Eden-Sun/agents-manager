package shellstream

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/maphash"
	"strconv"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	Fast            = 50 * time.Millisecond
	Slow            = time.Second
	streamLines     = 200
	replayMaxBytes  = 256 * 1024
	replayMaxFrames = 1024
	observeCooldown = 60 * time.Second
	restartMin      = 100 * time.Millisecond
	restartMax      = 5 * time.Second
	longLived       = 5 * time.Second
	geometryEvery   = time.Second
	sizeWait        = 150 * time.Millisecond
	DefaultCols     = 80
	DefaultRows     = 24
	sizeMax         = 500
	broadcastCap    = 16
)

type Cadence struct {
	idleSteps uint32
}

func (c Cadence) Delay() time.Duration {
	return min(Fast*time.Duration(uint64(1)<<min(c.idleSteps, 16)), Slow)
}

func (c *Cadence) Observe(changed bool) {
	if changed {
		c.idleSteps = 0
		return
	}
	c.idleSteps = min(c.idleSteps+1, 8)
}

func (c *Cadence) Reset() {
	c.idleSteps = 0
}

var fingerprintSeed = maphash.MakeSeed()

func Fingerprint(text string, cols, rows *uint32) uint64 {
	var h maphash.Hash
	h.SetSeed(fingerprintSeed)
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(len(text)))
	_, _ = h.Write(n[:])
	_, _ = h.WriteString(text)
	for _, v := range []*uint32{cols, rows} {
		if v == nil {
			_ = h.WriteByte(0)
			continue
		}
		_ = h.WriteByte(1)
		binary.LittleEndian.PutUint32(n[:4], *v)
		_, _ = h.Write(n[:4])
	}
	return h.Sum64()
}

type Body interface{ isBody() }

type Snapshot struct {
	Text string
	Cols *uint32
	Rows *uint32
}

type Raw struct {
	Full  bool
	Cols  uint32
	Rows  uint32
	Bytes []byte
}

func (Snapshot) isBody() {}
func (Raw) isBody()      {}

type Frame struct {
	Seq  uint64
	Body Body
}

func (f *Frame) Message() []byte {
	var v map[string]any
	switch b := f.Body.(type) {
	case Snapshot:
		v = map[string]any{"type": "frame", "seq": f.Seq, "text": b.Text, "cols": b.Cols, "rows": b.Rows}
	case Raw:
		v = map[string]any{"type": "raw", "seq": f.Seq, "full": b.Full, "cols": b.Cols, "rows": b.Rows, "data": base64.StdEncoding.EncodeToString(b.Bytes)}
	}
	return mustMarshal(v)
}

func (f *Frame) size() int {
	switch b := f.Body.(type) {
	case Snapshot:
		return len(b.Text)
	case Raw:
		return len(b.Bytes)
	}
	return 0
}

func (f *Frame) isFull() bool {
	if r, ok := f.Body.(Raw); ok {
		return r.Full
	}
	return true
}

func ErrorMessage(code string) []byte {
	return mustMarshal(map[string]any{"type": "error", "code": code})
}

func mustMarshal(v any) []byte {
	raw, err := serdejson.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func ErrorCode(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return "error"
	}
	switch lc.Kind {
	case ports.LcNotFound, ports.LcNotFoundValue:
		return "not_found"
	case ports.LcUpstream:
		return "upstream"
	case ports.LcBad, ports.LcBadValue:
		return "bad_request"
	case ports.LcConflict, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
		return "error"
	}
	return "error"
}

func ParseSize(text string) (uint32, uint32, bool) {
	var obj map[string]json.RawMessage
	if serdejson.UnmarshalString(text, &obj) != nil {
		return 0, 0, false
	}
	var typ string
	if raw, ok := obj["type"]; !ok || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &typ) != nil || typ != "size" {
		return 0, 0, false
	}
	cols, ok1 := sizeField(obj["cols"])
	rows, ok2 := sizeField(obj["rows"])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return cols, rows, true
}

func sizeField(raw json.RawMessage) (uint32, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(string(raw), 10, 32)
	if err != nil || n < 1 || n > sizeMax {
		return 0, false
	}
	return uint32(n), true
}
