//go:build unix

package portal

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type deadlineRecorder struct {
	http.ResponseWriter
	mu    sync.Mutex
	calls []time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.mu.Lock()
	d.calls = append(d.calls, t)
	d.mu.Unlock()
	return nil
}

func (d *deadlineRecorder) Unwrap() http.ResponseWriter { return d.ResponseWriter }

func (d *deadlineRecorder) snapshot() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]time.Time(nil), d.calls...)
}

func TestUploadReadDeadlineIsSetAndClearedAfterTheBody(t *testing.T) {
	e, _, token := uploadEnv(t, time.Minute)
	var mu sync.Mutex
	var recorders []*deadlineRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &deadlineRecorder{ResponseWriter: w}
		mu.Lock()
		recorders = append(recorders, rec)
		mu.Unlock()
		e.portal.Handler().ServeHTTP(rec, r)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	waitCalls := func(n int) *deadlineRecorder {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			if len(recorders) > n {
				rec := recorders[n]
				mu.Unlock()
				if len(rec.snapshot()) >= 2 {
					return rec
				}
			} else {
				mu.Unlock()
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("request %d never reached the upload deadline clear", n)
		return nil
	}
	assertCleared := func(rec *deadlineRecorder, what string) {
		t.Helper()
		calls := rec.snapshot()
		if len(calls) < 2 {
			t.Fatalf("%s: read deadline calls = %v, want set then clear", what, calls)
		}
		if calls[0].IsZero() || time.Until(calls[0]) < UploadReadTimeout-time.Minute || time.Until(calls[0]) > UploadReadTimeout {
			t.Fatalf("%s: first read deadline = %v, want about now+%v", what, calls[0], UploadReadTimeout)
		}
		if !calls[len(calls)-1].IsZero() {
			t.Fatalf("%s: last read deadline = %v, want cleared", what, calls[len(calls)-1])
		}
	}

	resp, err := client().Post(srv.URL+"/s/"+token+"/api/upload?name=x.txt", "application/octet-stream", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload status = %d", resp.StatusCode)
	}
	assertCleared(waitCalls(0), "successful upload")

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	hdr := fmt.Sprintf("POST /s/%s/api/upload?name=x.txt HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\nContent-Length: 100\r\nConnection: close\r\n\r\n", token, addr)
	if _, err := io.WriteString(c, hdr+"abc"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	assertCleared(waitCalls(1), "upload with a truncated body")
}
