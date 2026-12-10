package admin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type slowBody struct {
	chunks [][]byte
	gap    time.Duration
}

func (s *slowBody) Read(p []byte) (int, error) {
	if len(s.chunks) == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.gap)
	n := copy(p, s.chunks[0])
	if n == len(s.chunks[0]) {
		s.chunks = s.chunks[1:]
	} else {
		s.chunks[0] = s.chunks[0][n:]
	}
	return n, nil
}

type countingCloser struct {
	io.Closer
	n int
}

func (c *countingCloser) Close() error {
	c.n++
	if c.Closer != nil {
		return c.Closer.Close()
	}
	return nil
}

func ioFile(t *testing.T, host string, size uint64, head string, body io.Reader, closer io.Closer) (*RemoteFile, *countingCloser) {
	t.Helper()
	download, ok := HostDownloadSlot(host).TryAcquire()
	if !ok {
		t.Fatal("download slot")
	}
	permit, ok := HostSlot(host).TryAcquire()
	if !ok {
		t.Fatal("host slot")
	}
	cc := &countingCloser{Closer: closer}
	return &RemoteFile{Len: size, Head: []byte(head), Body: body, closer: cc, permit: permit, download: download}, cc
}

func slotsFree(host string) bool {
	return len(HostSlot(host)) == 0 && len(HostDownloadSlot(host)) == 0
}

func TestTheIdleWatchdogIsRearmedForEveryChunk(t *testing.T) {
	host := "io-rearm"
	body := &slowBody{gap: 40 * time.Millisecond}
	for range 6 {
		body.chunks = append(body.chunks, []byte("abcd"))
	}
	f, cc := ioFile(t, host, 2+24, "hd", body, nil)
	var out bytes.Buffer
	if err := f.CopyTo(bg, &out, 120*time.Millisecond); err != nil {
		t.Fatalf("six chunks 40ms apart must outlive a 120ms idle limit: %v", err)
	}
	if out.String() != "hd"+strings.Repeat("abcd", 6) || cc.n != 1 || !slotsFree(host) {
		t.Fatalf("out=%q closes=%d", out.String(), cc.n)
	}
}

func TestAnIdleStreamIsClosedAndCloseInterruptsTheRead(t *testing.T) {
	host := "io-idle"
	pr, pw := io.Pipe()
	defer pw.Close()
	f, cc := ioFile(t, host, 100, "hd", pr, pr)
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- f.CopyTo(bg, &out, 50*time.Millisecond) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStreamIdle) {
			t.Fatalf("want idle, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watchdog never broke the blocked read")
	}
	if out.String() != "hd" || cc.n != 1 || !slotsFree(host) {
		t.Fatalf("out=%q closes=%d free=%v", out.String(), cc.n, slotsFree(host))
	}
}

func TestAClientThatGoesAwayClosesTheStream(t *testing.T) {
	host := "io-gone"
	pr, pw := io.Pipe()
	defer pw.Close()
	f, cc := ioFile(t, host, 100, "", pr, pr)
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- f.CopyTo(ctx, io.Discard, time.Hour) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStreamCancelled) {
			t.Fatalf("want cancelled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel never broke the blocked read")
	}
	if cc.n != 1 || !slotsFree(host) {
		t.Fatalf("closes=%d free=%v", cc.n, slotsFree(host))
	}
}

func TestATruncatedStreamIsAnErrorAndIsNeverPadded(t *testing.T) {
	host := "io-short"
	f, _ := ioFile(t, host, 10, "hd", strings.NewReader("abc"), nil)
	var out bytes.Buffer
	if err := f.CopyTo(bg, &out, time.Second); !errors.Is(err, ErrStreamTruncated) {
		t.Fatalf("want truncated, got %v", err)
	}
	if out.String() != "hdabc" || !slotsFree(host) {
		t.Fatalf("out=%q", out.String())
	}
	f, _ = ioFile(t, host, 10, "hd", strings.NewReader("abc"), nil)
	if got, err := f.Collect(bg, time.Second); !errors.Is(err, ErrStreamTruncated) || got != nil {
		t.Fatalf("collect: %q %v", got, err)
	}
}

func TestBytesPastTheDeclaredLengthAreNotSent(t *testing.T) {
	host := "io-long"
	f, _ := ioFile(t, host, 5, "hd", strings.NewReader("abcdefgh"), nil)
	var out bytes.Buffer
	if err := f.CopyTo(bg, &out, time.Second); err != nil || out.String() != "hdabc" {
		t.Fatalf("out=%q err=%v", out.String(), err)
	}
	f, _ = ioFile(t, host, 1, "hd", strings.NewReader(""), nil)
	if err := f.CopyTo(bg, &out, time.Second); !errors.Is(err, ErrStreamTruncated) {
		t.Fatalf("a head longer than the declared length: %v", err)
	}
	if !slotsFree(host) {
		t.Fatal("slots leaked")
	}
}

func TestCollectFailsOnceTheHostAuthorityIsReplaced(t *testing.T) {
	host := "io-fence"
	conn, auth, _, _ := newTestConn(t.TempDir(), host)
	f, _ := ioFile(t, host, 5, "hd", &fencedBody{conn: conn, r: strings.NewReader("abc")}, nil)
	f.conn = conn
	if got, err := f.Collect(bg, time.Second); err != nil || string(got) != "hdabc" {
		t.Fatalf("%q %v", got, err)
	}
	f, _ = ioFile(t, host, 2, "hd", nil, nil)
	f.conn = conn
	auth.current.Store(false)
	if _, err := f.Collect(bg, time.Second); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("want superseded, got %v", err)
	}
}

func TestRemoteFileCloseIsIdempotent(t *testing.T) {
	host := "io-close"
	f, cc := ioFile(t, host, 1, "", nil, nil)
	other, ok := HostSlot(host).TryAcquire()
	if !ok {
		t.Fatal("second slot")
	}
	for range 3 {
		_ = f.Close()
	}
	if cc.n != 1 || len(HostSlot(host)) != 1 {
		t.Fatalf("closes=%d held=%d", cc.n, len(HostSlot(host)))
	}
	other.Release()
}

func TestStreamResponseAbortsTheConnectionInsteadOfPadding(t *testing.T) {
	host := "io-http"
	serve := func(size uint64, body string) (int, string, error) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f, _ := ioFile(t, host, size, "hd", strings.NewReader(body), nil)
			StreamResponse(w, r, "a.txt", f)
		}))
		defer srv.Close()
		res, err := http.Get(srv.URL)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		if res.Header.Get("Content-Disposition") == "" || res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("headers: %v", res.Header)
		}
		return res.StatusCode, string(got), err
	}
	if code, got, err := serve(5, "abc"); code != 200 || got != "hdabc" || err != nil {
		t.Fatalf("%d %q %v", code, got, err)
	}
	code, got, err := serve(10, "abc")
	if code != 200 || err == nil || got != "hdabc" {
		t.Fatalf("a short file must break the connection with only the real bytes: %d %q %v", code, got, err)
	}
	if !slotsFree(host) {
		t.Fatal("slots leaked")
	}
}
