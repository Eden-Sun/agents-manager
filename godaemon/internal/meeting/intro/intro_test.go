package intro

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func wav(rate uint32, parts ...[2]int) string {
	var pcm bytes.Buffer
	for _, p := range parts {
		for range p[1] {
			_ = binary.Write(&pcm, binary.LittleEndian, int16(p[0]))
		}
	}
	var b bytes.Buffer
	b.WriteString("RIFF\x00\x00\x00\x00WAVEJUNK\x03\x00\x00\x00abc\x00fmt \x10\x00\x00\x00")
	for _, v := range []any{uint16(1), uint16(1), rate, 2 * rate, uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(pcm.Len()))
	b.Write(pcm.Bytes())
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func wait(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not in time")
		}
	}
}

func (m *Maker) idle() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.busy }

func TestTheSentenceIsMadeOnceAndReplacedWithTheName(t *testing.T) {
	const rate = voicecall.SampleRate
	var asked atomic.Int32
	var text atomic.Value
	m := &Maker{Dir: filepath.Join(t.TempDir(), "x"), Say: func(_ context.Context, script string, in []byte) (string, error) {
		asked.Add(1)
		text.Store(string(in))
		return wav(rate, [2]int{0, rate}, [2]int{3000, 2 * rate}, [2]int{1, rate}), nil
	}}
	if m.Frames("弱雞", "") != nil {
		t.Fatal("frames out of nothing")
	}
	for range 3 {
		m.Prepare(t.Context(), Target{Name: "弱雞", Style: ""})
		wait(t, m.idle)
	}
	if asked.Load() != 1 || text.Load() != "在這場會議裡，你的名字是弱雞。"+introline.Rules {
		t.Fatal(asked.Load(), text.Load())
	}
	if n := len(m.Frames("弱雞", "")); n != 105 {
		t.Fatalf("%d frames of two seconds", n)
	}
	m.Prepare(t.Context(),
		Target{Name: "弱雞", Style: "請用台灣的說法"},
		Target{Name: "若姬", Style: "請用柔和的女聲，用台灣的說法"},
	)
	wait(t, m.idle)
	files, _ := os.ReadDir(m.Dir)
	if asked.Load() != 3 || len(files) != 2 || m.Frames("弱雞", "") != nil || m.Frames("弱雞", "請用台灣的說法") == nil || m.Frames("若姬", "請用柔和的女聲，用台灣的說法") == nil {
		t.Fatal(asked.Load(), text.Load(), files)
	}
	m.Prepare(t.Context(), Target{Name: "[[slnc 9000]] Old  Joe", Style: ""})
	wait(t, m.idle)
	files, _ = os.ReadDir(m.Dir)
	if text.Load() != "在這場會議裡，你的名字是slnc 9000 Old Joe。"+introline.Rules || len(files) != 1 || m.Frames("弱雞", "請用台灣的說法") != nil {
		t.Fatal(text.Load(), files)
	}
}

func TestWhatCannotBeUsedIsNotKept(t *testing.T) {
	const rate = voicecall.SampleRate
	for name, out := range map[string]string{
		"nothing": "", "no base64": "!!", "another rate": wav(16000, [2]int{3000, 2 * rate}), "silent": wav(rate, [2]int{5, 2 * rate}),
		"too short": wav(rate, [2]int{3000, 100}), "too long": wav(rate, [2]int{3000, 61 * rate}),
	} {
		m := &Maker{Dir: t.TempDir(), Say: func(context.Context, string, []byte) (string, error) { return out, nil }}
		m.Prepare(t.Context(), Target{Name: "a"})
		wait(t, m.idle)
		if files, _ := os.ReadDir(m.Dir); len(files) != 0 || m.Frames("a", "") != nil {
			t.Errorf("%s: %v", name, files)
		}
	}
	var asked atomic.Int32
	m := &Maker{Dir: t.TempDir(), Say: func(context.Context, string, []byte) (string, error) { asked.Add(1); return "", errors.New("no") }}
	for _, name := range []string{"a", "a", "b"} {
		m.Prepare(t.Context(), Target{Name: name})
		wait(t, m.idle)
	}
	if asked.Load() != 2 {
		t.Errorf("asked %d times", asked.Load())
	}
}

func TestTheVoiceIsChosenOnTheMac(t *testing.T) {
	bin := t.TempDir()
	voices := filepath.Join(bin, "voices")
	fake := "#!/bin/sh\nif [ \"$2\" = '?' ]; then cat '" + voices + "'; exit 0; fi\nwhile [ $# -gt 0 ]; do case $1 in -v) v=$2;; -o) o=$2;; esac; shift; done\n{ echo \"$v\"; cat; } > \"$o\"\n"
	if err := os.WriteFile(filepath.Join(bin, "say"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	const other = "Samantha            en_US    # Hello zh_TW \n"
	for _, c := range []struct{ list, want string }{
		{other + "Tingting            zh_CN    # 你好\nEddy (Chinese (Taiwan)) zh_TW    # 您好\nMeijia              zh_TW    # 您好\n", "Meijia"},
		{other + "Flo (中文（台灣）)        zh_TW    # 你好\nMeijia (中文（台灣）)     zh_TW    # 你好\n", "Meijia"},
		{other + "Tingting            zh_CN    # 你好\nEddy (Chinese (Taiwan)) zh_TW    # 您好\n", "Eddy (Chinese (Taiwan))"},
		{"Lili (Premium)      zh_CN    # 你好\nTingting            zh_CN    # 你好\n", "Tingting"},
		{"Samantha            en_US    # Hello\n", ""},
	} {
		if err := os.WriteFile(voices, []byte(c.list), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/sh", "-c", Script)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + t.TempDir()}
		cmd.Stdin = strings.NewReader("text")
		out, err := cmd.Output()
		raw, _ := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(out)), ""))
		if c.want == "" {
			if err == nil {
				t.Error("spoke without a Chinese voice")
			}
		} else if err != nil || string(raw) != c.want+"\ntext" {
			t.Errorf("%q %v, want %q", raw, err, c.want)
		}
	}
}

func TestAnotherSentenceIsItsOwnShortFile(t *testing.T) {
	const rate = voicecall.SampleRate
	dir := t.TempDir()
	out := wav(rate, [2]int{3000, rate * 7 / 10})
	say := func(context.Context, string, []byte) (string, error) { return out, nil }
	cue := &Maker{Dir: dir, Say: say, Prefix: "cue-", Min: rate / 2}
	if cue.Text("請只說嗨。") != nil {
		t.Fatal("a cue before it was made")
	}
	cue.PrepareText(t.Context(), "請只說嗨。")
	wait(t, cue.idle)
	names := &Maker{Dir: dir, Say: func(context.Context, string, []byte) (string, error) { return wav(rate, [2]int{3000, 2 * rate}), nil }}
	names.Prepare(t.Context(), Target{Name: "a"})
	wait(t, names.idle)
	if len(cue.Text("請只說嗨。")) == 0 || names.Frames("a", "") == nil {
		t.Fatal("one removed the other")
	}
}

func TestANewSentenceNeverPlaysTheOldFile(t *testing.T) {
	m := &Maker{Dir: t.TempDir(), Prefix: "line-", Min: 1, Tight: true}
	if err := os.WriteFile(m.path("舊的一句。"), make([]byte, voicecall.FrameBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.Text("舊的一句。") == nil || m.Text(introline.Opening) != nil {
		t.Fatal("the file of another sentence was used")
	}
}

func TestTheOpeningLineIsAtNormalSpeedAndTightAndNamesAreUnchanged(t *testing.T) {
	const rate = voicecall.SampleRate
	scripts := map[string]string{}
	say := func(kind string) func(context.Context, string, []byte) (string, error) {
		return func(_ context.Context, script string, _ []byte) (string, error) {
			scripts[kind] = script
			return wav(rate, [2]int{0, rate}, [2]int{3000, rate}, [2]int{0, rate}), nil
		}
	}
	dir := t.TempDir()
	line := &Maker{Dir: dir, Say: say("line"), Prefix: "line-", Min: rate / 2, Tight: true}
	loose := &Maker{Dir: dir, Prefix: "line-", Min: rate / 2}
	names := &Maker{Dir: dir, Say: say("name")}
	if line.path(introline.Opening) == loose.path(introline.Opening) {
		t.Fatal("a sound made at another trim would be reused")
	}
	sum := sha256.Sum256([]byte("1\nx"))
	if filepath.Base(names.path("x")) != "name-"+hex.EncodeToString(sum[:8])+".pcm" {
		t.Fatal("the name sentences changed their file")
	}
	line.PrepareText(t.Context(), introline.Opening)
	wait(t, line.idle)
	names.PrepareText(t.Context(), "a name")
	wait(t, names.idle)
	if scripts["line"] != Script || scripts["name"] != Script || !strings.Contains(Script, " -r 210 ") {
		t.Fatal(scripts)
	}
	sound := func(m *Maker, sentence string) int {
		pcm, err := os.ReadFile(m.path(sentence))
		if err != nil {
			t.Fatal(err)
		}
		return len(pcm) / 2
	}
	if n := sound(line, introline.Opening); n != rate {
		t.Fatalf("the line keeps silence: %d samples", n)
	}
	if n := sound(names, "a name"); n != rate+2*calm {
		t.Fatalf("the name sentence changed its trim: %d samples", n)
	}
}
