package httpx

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type endless struct{ read int64 }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.read += int64(len(p))
	return len(p), nil
}

func TestReadCappedReturnsABodyUpToTheLimitAndRefusesMore(t *testing.T) {
	for _, n := range []int{0, 1, 15, 16} {
		raw, err := ReadCapped(bytes.NewReader(bytes.Repeat([]byte("a"), n)), 16)
		if err != nil || len(raw) != n {
			t.Fatalf("%d bytes under a 16 byte cap: len=%d err=%v", n, len(raw), err)
		}
	}
	if _, err := ReadCapped(bytes.NewReader(bytes.Repeat([]byte("a"), 17)), 16); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("17 bytes under a 16 byte cap: %v", err)
	}
}

func TestReadCappedStopsReadingAnEndlessBody(t *testing.T) {
	src := &endless{}
	if _, err := ReadCapped(src, 1<<10); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("endless body: %v", err)
	}
	if src.read > 1<<20 {
		t.Fatalf("read %d bytes of an endless body under a 1 KiB cap", src.read)
	}
}

func TestReadCappedPassesReadErrorsThrough(t *testing.T) {
	boom := errors.New("boom")
	if _, err := ReadCapped(io.MultiReader(bytes.NewReader([]byte("ab")), errReader{boom}), 16); !errors.Is(err, boom) {
		t.Fatalf("read error: %v", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
