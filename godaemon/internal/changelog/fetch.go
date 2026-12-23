package changelog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	requestTimeout  = 20 * time.Second
	maxRedirects    = 10
	maxFeedBytes    = 2 * 1024 * 1024
	maxSourceBytes  = 16 * 1024 * 1024
	maxPointerBytes = 256
)

var errTooManyRedirects = errors.New("too many redirects")

type portTransport struct{ port ports.APIHTTPPort }

func (t portTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.port.RoundTrip(req)
}

func (s *Service) client(follow bool) *http.Client {
	c := &http.Client{Transport: portTransport{s.http}, Timeout: requestTimeout}
	c.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
		switch {
		case !follow:
			return http.ErrUseLastResponse
		case len(via) > maxRedirects:
			return errTooManyRedirects
		}
		return nil
	}
	return c
}

func retryable(err error) bool {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func statusText(code int) string {
	text := http.StatusText(code)
	if text == "" {
		text = "<unknown status code>"
	}
	return fmt.Sprintf("%d %s", code, text)
}

func (s *Service) send(ctx context.Context, url, what string, follow bool) (*http.Response, error) {
	client := s.client(follow)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, fmt.Errorf("抓 %s 失敗：%w", what, err)
		}
		req.Header.Set("User-Agent", "agents-manager")
		resp, err := client.Do(req)
		if ctx.Err() != nil {
			if err == nil {
				resp.Body.Close()
			}
			return nil, ctx.Err()
		}
		retry := attempt < len(upstreamupdate.HTTPRetryDelays)
		switch {
		case err == nil && resp.StatusCode < 500:
			return resp, nil
		case err == nil:
			resp.Body.Close()
			if !retry {
				return nil, fmt.Errorf("抓 %s 失敗：HTTP %s", what, statusText(resp.StatusCode))
			}
			slog.Warn("抓 "+what+" 回 5xx，準備重試", "url", url, "status", resp.StatusCode, "attempt", attempt+1)
		case retry && retryable(err):
			slog.Warn("抓 "+what+" 逾時或連線失敗，準備重試", "url", url, "error", err, "attempt", attempt+1)
		default:
			slog.Warn("抓 "+what+" 失敗", "url", url, "error", err)
			reason := "error sending request"
			if errors.Is(err, errTooManyRedirects) {
				reason = "error following redirect"
			}
			return nil, fmt.Errorf("抓 %s 失敗：%s for url (%s)", what, reason, url)
		}
		if err := s.clock.Sleep(ctx, upstreamupdate.HTTPRetryDelays[attempt]); err != nil {
			return nil, err
		}
	}
}

func readBody(ctx context.Context, r io.Reader, what string) ([]byte, error) {
	raw, err := io.ReadAll(r)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		slog.Warn("讀 "+what+" 失敗", "error", err)
		return nil, fmt.Errorf("讀 %s 失敗：error decoding response body", what)
	}
	return raw, nil
}

func (s *Service) getFeed(ctx context.Context, url string) (string, error) {
	resp, err := s.send(ctx, url, "CHANGELOG", true)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("抓 CHANGELOG 失敗：HTTP %s", statusText(resp.StatusCode))
	}
	raw, err := readBody(ctx, io.LimitReader(resp.Body, maxSourceBytes+1), "CHANGELOG")
	if err != nil {
		return "", err
	}
	if len(raw) > maxSourceBytes {
		return "", fmt.Errorf("抓 CHANGELOG 失敗：內容超過 %d 位元組", maxSourceBytes)
	}
	return utf8lossy.String(raw), nil
}

func (s *Service) getPinned(ctx context.Context, allowed []string, url string, limit int64, what string) (string, error) {
	if !slices.ContainsFunc(allowed, func(p string) bool { return strings.HasPrefix(url, p) }) {
		return "", fmt.Errorf("%s：%s 不在允許的來源清單裡", what, url)
	}
	resp, err := s.send(ctx, url, what, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("抓 %s 失敗：HTTP %s", what, statusText(resp.StatusCode))
	}
	tooBig := fmt.Errorf("抓 %s 失敗：內容超過 %d 位元組", what, limit)
	if resp.ContentLength > limit {
		return "", tooBig
	}
	raw, err := readBody(ctx, io.LimitReader(resp.Body, limit+1), what)
	if err != nil {
		return "", err
	}
	if int64(len(raw)) > limit {
		return "", tooBig
	}
	return utf8lossy.String(raw), nil
}

func (s *Service) fetchFeed(ctx context.Context, kind string) (string, error) {
	switch kind {
	case "claude":
		return s.getFeed(ctx, claudeURL)
	case "herdr":
		return s.getFeed(ctx, herdrURL)
	case "codex":
		raw, err := s.getFeed(ctx, codexReleasesAPI)
		if err != nil {
			return "", err
		}
		return upstreamupdate.CodexReleasesToMD(raw)
	case "agy":
		md, first := s.getPinned(ctx, allowedPrefixes, agyURL, maxFeedBytes, "agy CHANGELOG.md")
		if first == nil {
			if len(Parse(md)) > 0 {
				return md, nil
			}
			first = errors.New("agy CHANGELOG.md 格式無法解析")
		}
		raw, second := s.getPinned(ctx, allowedPrefixes, agyReleasesAPI, maxFeedBytes, "agy releases")
		if second != nil {
			return "", fmt.Errorf("%w；備援也失敗：%w", first, second)
		}
		return upstreamupdate.CodexReleasesToMD(raw)
	case "grok":
		pointer, err := s.getPinned(ctx, allowedPrefixes, upstreamupdate.GrokStableURL, maxPointerBytes, "grok stable 指標")
		if err != nil {
			return "", err
		}
		version, err := upstreamupdate.GrokLatest(pointer)
		if err != nil {
			return "", err
		}
		url, err := grokFeedURL(version)
		if err != nil {
			return "", err
		}
		return s.getPinned(ctx, allowedPrefixes, url, maxFeedBytes, "grok changelog")
	}
	return "", fmt.Errorf("%s 沒有 changelog 來源", kind)
}

func (s *Service) releaseFeed(ctx context.Context, url string) (string, error) {
	raw, err := s.getPinned(ctx, append(slices.Clone(allowedPrefixes), url), url, maxFeedBytes, "GitHub Releases 備援")
	if err != nil {
		return "", err
	}
	return upstreamupdate.CodexReleasesToMD(raw)
}

func (s *Service) releaseSections(ctx context.Context, url, to string) ([]Section, error) {
	md, err := s.read(ctx, releaseKey(url), func(ctx context.Context) (string, error) {
		return s.releaseFeed(ctx, url)
	}, func(md string) bool { return covers(codexSections(md), to) })
	if err != nil {
		return nil, err
	}
	all := codexSections(md)
	if !covers(all, to) {
		return nil, fmt.Errorf("GitHub Releases 裡沒有 %s 這一版的段落", to)
	}
	return all, nil
}

func (s *Service) TargetSections(ctx context.Context, kind, to string) ([]Section, error) {
	primary, primaryErr := s.read(ctx, kind, s.feed(kind), func(text string) bool {
		return covers(SourceSections(kind, text), to)
	})
	if primaryErr == nil {
		if all := SourceSections(kind, primary); covers(all, to) {
			return all, nil
		}
	}
	if url, ok := releasesURL(kind); ok {
		all, err := s.releaseSections(ctx, url, to)
		if err != nil {
			return nil, fmt.Errorf("CHANGELOG 缺少 %s 或抓取／解析失敗；備援也失敗：%w", to, err)
		}
		return all, nil
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fmt.Errorf("CHANGELOG 裡沒有 %s 這一版的段落", to)
}
