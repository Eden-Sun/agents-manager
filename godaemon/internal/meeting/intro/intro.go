package intro

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const (
	version  = "1"
	prefix   = "name-"
	suffix   = ".pcm"
	loud     = 200
	calm     = voicecall.SampleRate / 20
	shortest = voicecall.SampleRate
	longest  = 25 * voicecall.SampleRate
	makeWait = 20 * time.Second
	firstTry = 30 * time.Second
	lastTry  = 10 * time.Minute
)

const (
	nameRate = 210
	CueRate  = 315
)

const Script = `set -u
v=$(say -v '?' | awk '
  { sub(/#.*/, ""); at = match($0, / (zh_TW|zh_CN) /); if (!at) next; name = substr($0, 1, at - 1); sub(/ +$/, "", name); tw = substr($0, at + 1, 5) == "zh_TW" }
  { rank = tw ? 2 : 4 }
  tw && name ~ /^Meijia/ { rank = 1; name = "Meijia" }
  !tw && name ~ /^Tingting/ { rank = 3; name = "Tingting" }
  { if (!best || rank < best) { best = rank; pick = name } }
  END { print pick }')
[ -n "$v" ] || exit 3
d=$(mktemp -d "${TMPDIR:-/tmp}/am-name.XXXXXX") || exit 4
trap 'rm -rf "${d:?}"' EXIT
say -v "$v" -r 210 --file-format=WAVE --data-format=LEI16@24000 -o "$d/name.wav" -f - || exit 5
base64 < "$d/name.wav"
`

type Maker struct {
	Dir    string
	Prefix string
	Min    int
	Rate   int
	Tight  bool
	Say    func(ctx context.Context, script string, text []byte) (string, error)

	mu    sync.Mutex
	busy  bool
	tried string
	wait  time.Duration
	next  time.Time
}

func (m *Maker) path(sentence string) string {
	key := version + "\n" + sentence
	if m.Rate != 0 || m.Tight {
		key = fmt.Sprintf("%s\nrate=%d tight=%t\n%s", version, m.rate(), m.Tight, sentence)
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(m.Dir, m.prefix()+hex.EncodeToString(sum[:8])+suffix)
}

func (m *Maker) rate() int {
	if m.Rate != 0 {
		return m.Rate
	}
	return nameRate
}

func (m *Maker) script() string {
	return strings.Replace(Script, fmt.Sprintf(" -r %d ", nameRate), fmt.Sprintf(" -r %d ", m.rate()), 1)
}

func (m *Maker) pad() int {
	if m.Tight {
		return 0
	}
	return 2 * calm
}

func (m *Maker) prefix() string {
	if m.Prefix != "" {
		return m.Prefix
	}
	return prefix
}

func (m *Maker) min() int {
	if m.Min != 0 {
		return m.Min
	}
	return shortest
}

func (m *Maker) Frames(name, style string) [][]byte {
	out := m.Text(introline.Sentence(name, style))
	if out == nil {
		slog.Warn("meeting: no spoken sentence with the name yet; the call goes on without it")
	}
	return out
}

func (m *Maker) Text(sentence string) [][]byte {
	pcm, err := os.ReadFile(m.path(sentence))
	if err != nil || len(pcm) < 2*m.min() || len(pcm) > 2*longest {
		return nil
	}
	var out [][]byte
	for len(pcm) > 0 {
		frame := make([]byte, voicecall.FrameBytes)
		pcm = pcm[copy(frame, pcm):]
		out = append(out, frame)
	}
	return out
}

type Target struct {
	Name  string
	Style string
}

func (m *Maker) Prepare(ctx context.Context, targets ...Target) {
	sentences := make([]string, 0, len(targets))
	for _, t := range targets {
		sentences = append(sentences, introline.Sentence(t.Name, t.Style))
	}
	m.PrepareText(ctx, sentences...)
}

func (m *Maker) PrepareText(ctx context.Context, sentences ...string) {
	if len(sentences) == 0 {
		return
	}
	want := make(map[string]bool, len(sentences))
	var missing []struct{ sentence, path string }
	var key strings.Builder
	for _, sentence := range sentences {
		path := m.path(sentence)
		key.WriteString(sentence)
		key.WriteByte(0)
		if want[path] {
			continue
		}
		want[path] = true
		if _, err := os.Stat(path); err != nil {
			missing = append(missing, struct{ sentence, path string }{sentence, path})
		}
	}
	if len(missing) == 0 {
		m.prune(want)
		return
	}
	sig := key.String()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tried != sig {
		m.tried, m.wait, m.next = sig, firstTry, time.Time{}
	}
	if m.busy || time.Now().Before(m.next) {
		return
	}
	m.busy = true
	go func() {
		defer gosafe.Recover("meeting name sentence")
		defer func() {
			m.mu.Lock()
			m.busy, m.next, m.wait = false, time.Now().Add(m.wait), min(lastTry, 2*m.wait)
			m.mu.Unlock()
		}()
		allOK := true
		for _, item := range missing {
			sub, cancel := context.WithTimeout(ctx, makeWait)
			err := m.create(sub, item.sentence, item.path)
			cancel()
			if err != nil {
				allOK = false
				if !errors.Is(err, ErrNoMac) {
					slog.Warn("meeting: the spoken sentence with the name could not be made", "error", err)
				}
				break
			}
		}
		if allOK {
			m.prune(want)
		}
	}()
}

var ErrNoMac = errors.New("no Mac is connected")

func (m *Maker) prune(keep map[string]bool) {
	old, _ := filepath.Glob(filepath.Join(m.Dir, m.prefix()+"*"))
	for _, p := range old {
		if !keep[p] {
			_ = os.Remove(p)
		}
	}
}

func (m *Maker) create(ctx context.Context, sentence, path string) error {
	out, err := m.Say(ctx, m.script(), []byte(sentence))
	if err != nil {
		return err
	}
	wav, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(out), ""))
	if err != nil {
		return err
	}
	pcm, err := speech(wav, m.min(), m.pad())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", pcm, 0o600); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	slog.Info("meeting: the spoken sentence with the name is ready", "ms", len(pcm)/2*1000/voicecall.SampleRate)
	return nil
}

func speech(wav []byte, least, pad int) ([]byte, error) {
	if len(wav) < 12 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return nil, errors.New("not a WAVE file")
	}
	known := false
	for at := wav[12:]; len(at) >= 8; {
		id, size := string(at[:4]), int(binary.LittleEndian.Uint32(at[4:]))
		body := at[8:]
		if id == "data" {
			if !known {
				return nil, errors.New("sound of an unknown format")
			}
			return trim(body[:min(size, len(body))&^1], least, pad)
		}
		if size > len(body) {
			break
		}
		if id == "fmt " && size >= 16 {
			known = binary.LittleEndian.Uint16(body[2:]) == 1 && binary.LittleEndian.Uint32(body[4:]) == voicecall.SampleRate && binary.LittleEndian.Uint16(body[14:]) == 16
		}
		at = body[min(len(body), size+size%2):]
	}
	return nil, errors.New("a WAVE file without sound")
}

func trim(pcm []byte, least, pad int) ([]byte, error) {
	first, last := -1, -1
	for i := 0; i < len(pcm); i += 2 {
		if x := int16(binary.LittleEndian.Uint16(pcm[i:])); x > loud || x < -loud {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return nil, errors.New("the sound is silent")
	}
	pcm = pcm[max(0, first-pad):min(len(pcm), last+2+pad)]
	if n := len(pcm) / 2; n < least || n > longest {
		return nil, fmt.Errorf("the sound has %d samples", n)
	}
	return pcm, nil
}
