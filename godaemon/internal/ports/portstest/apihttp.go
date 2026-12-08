package portstest

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type APIHTTPRequest struct {
	URL    string
	Method string
	Header http.Header
	Body   []byte
}

type FakeAPIHTTP struct {
	mu     sync.Mutex
	seen   []APIHTTPRequest
	Handle func(req *http.Request) (*http.Response, error)
}

func (f *FakeAPIHTTP) PortMode() ports.Mode { return ports.ModeReplay }

func (f *FakeAPIHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	f.mu.Lock()
	f.seen = append(f.seen, APIHTTPRequest{URL: req.URL.String(), Method: req.Method, Header: req.Header.Clone(), Body: body})
	handle := f.Handle
	f.mu.Unlock()
	if handle == nil {
		return nil, errors.New("portstest: no APIHTTP handler")
	}
	return handle(req)
}

func (f *FakeAPIHTTP) Seen() []APIHTTPRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]APIHTTPRequest(nil), f.seen...)
}

type ChunkBody struct {
	Chunks [][]byte
	Err    error
	Before func(index int)
	index  int
	rest   bytes.Reader
}

func (b *ChunkBody) Read(p []byte) (int, error) {
	for b.rest.Len() == 0 {
		if b.index >= len(b.Chunks) {
			if b.Err != nil {
				return 0, b.Err
			}
			return 0, io.EOF
		}
		if b.Before != nil {
			b.Before(b.index)
		}
		b.rest.Reset(b.Chunks[b.index])
		b.index++
	}
	return b.rest.Read(p)
}

func (b *ChunkBody) Close() error { return nil }
