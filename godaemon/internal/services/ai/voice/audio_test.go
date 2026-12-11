package voice

import (
	"os"
	"testing"
)

func TestOpusSamples(t *testing.T) {
	if n, ok := OpusSamples([]byte{0xFC, 1, 2}); !ok || n != 960 {
		t.Fatal(n, ok)
	}
	if _, ok := OpusSamples(nil); ok {
		t.Fatal("empty")
	}
}

func TestFixturesSniff(t *testing.T) {
	for name, want := range map[string]Format{"short.ogg": FormatOgg, "too-long.webm": FormatWebm} {
		b, err := os.ReadFile("../../../../../daemon/tests/fixtures/voice/" + name)
		if err != nil {
			t.Skip(err)
		}
		if f, _, err := Sniff(b); err != nil || f != want {
			t.Fatal(name, f, err)
		}
	}
}
