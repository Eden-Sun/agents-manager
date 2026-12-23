package releasetriagecheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

var ErrRetryable = errors.New("逾時或連線失敗")

type Response struct {
	Status int
	Length int64
	Body   io.ReadCloser
}

type HTTPClient interface {
	Get(url string, pinned bool) (Response, error)
}

const (
	maxFeedBytes    int64 = 2 * 1024 * 1024
	maxSourceBytes  int64 = 16 * 1024 * 1024
	maxPointerBytes int64 = 256
)

var defaultDelays = []time.Duration{500 * time.Millisecond, 1000 * time.Millisecond}

func sendGetWithRetry(c HTTPClient, url, what string, pinned bool, delays []time.Duration) (Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.Get(url, pinned)
		switch {
		case err == nil && resp.Status >= 500:
			resp.Body.Close()
			if attempt < len(delays) {
				time.Sleep(delays[attempt])
				continue
			}
			return Response{}, fmt.Errorf("抓 %s 失敗：HTTP %d", what, resp.Status)
		case err == nil:
			return resp, nil
		case errors.Is(err, ErrRetryable) && attempt < len(delays):
			time.Sleep(delays[attempt])
			continue
		default:
			return Response{}, fmt.Errorf("抓 %s 失敗：%w", what, err)
		}
	}
}

func isAllowed(allowed []string, url string) bool {
	for _, p := range allowed {
		if strings.HasPrefix(url, p) {
			return true
		}
	}
	return false
}

func getPinned(c HTTPClient, allowed []string, url string, max int64, what string, delays []time.Duration) (string, error) {
	if !isAllowed(allowed, url) {
		return "", fmt.Errorf("%s：%s 不在允許的來源清單裡", what, url)
	}
	resp, err := sendGetWithRetry(c, url, what, true, delays)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status > 299 {
		return "", fmt.Errorf("抓 %s 失敗：HTTP %d", what, resp.Status)
	}
	tooBig := fmt.Errorf("抓 %s 失敗：內容超過 %d 位元組", what, max)
	if resp.Length >= 0 && resp.Length > max {
		return "", tooBig
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return "", fmt.Errorf("讀 %s 失敗：%w", what, err)
	}
	if int64(len(raw)) > max {
		return "", tooBig
	}
	return strings.ToValidUTF8(string(raw), "�"), nil
}

func readCapped(r io.Reader, max int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, fmt.Errorf("內容超過 %d 位元組", max)
	}
	return raw, nil
}

type netHTTP struct {
	follow *http.Client
	pinned *http.Client
}

func newNetHTTP() HTTPClient {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return netHTTP{
		follow: &http.Client{Transport: transport, Timeout: 20 * time.Second},
		pinned: &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: noRedirect},
	}
}

func (n netHTTP) Get(url string, pinned bool) (Response, error) {
	c := n.follow
	if pinned {
		c = n.pinned
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("User-Agent", "agents-manager")
	resp, err := c.Do(req)
	if err != nil {
		var ne net.Error
		var op *net.OpError
		if (errors.As(err, &op) && op.Op == "dial") || (errors.As(err, &ne) && ne.Timeout()) {
			return Response{}, fmt.Errorf("%w：%v", ErrRetryable, err)
		}
		return Response{}, err
	}
	return Response{Status: resp.StatusCode, Length: resp.ContentLength, Body: resp.Body}, nil
}
