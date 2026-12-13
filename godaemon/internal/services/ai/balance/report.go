package balance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	reportURL        = "https://api.anthropic.com/v1/organizations/cost_report"
	analyticsURL     = "https://api.anthropic.com/v1/organizations/analytics/cost"
	analyticsBeta    = "analytics-usage-cost-2026-08-24"
	reportTimeout    = 15 * time.Second
	analyticsTimeout = 20 * time.Second
	reportTTL        = 600 * time.Second
	analyticsTTL     = 180 * time.Second
	maxReportBytes   = 32 << 20
	vendor           = "Anthropic"
)

type cached struct {
	at        ports.MonoTime
	startedAt string
	buckets   []Bucket
	refreshed *string
}

type Official struct {
	HTTP  ports.APIHTTPPort
	Clock ports.Clock

	mu        sync.Mutex
	report    *cached
	analytics *cached
}

func (o *Official) lookup(slot **cached, start string, ttl time.Duration) *cached {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := *slot; c != nil && c.startedAt == start && o.Clock.Since(c.at) < ttl {
		return c
	}
	return nil
}

func (o *Official) keep(slot **cached, c *cached) *cached {
	o.mu.Lock()
	defer o.mu.Unlock()
	c.at = o.Clock.MonoNow()
	*slot = c
	return c
}

func (o *Official) Invalidate() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.report, o.analytics = nil, nil
}

func escape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

func withPage(base string, page *string) string {
	if page == nil {
		return base
	}
	return base + "&page=" + escape(*page)
}

func (o *Official) get(ctx context.Context, name, target, key, beta string, timeout time.Duration, errorChars int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("error building request")
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", "2023-06-01")
	if beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	resp, err := o.HTTP.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("error sending request for url (%s)", target)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxReportBytes+1))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		reason := http.StatusText(resp.StatusCode)
		if reason == "" {
			reason = "<unknown status code>"
		}
		text := strings.ReplaceAll(strings.ToValidUTF8(string(body), "�"), key, "<redacted>")
		if r := []rune(text); errorChars > 0 && len(r) > errorChars {
			text = string(r[:errorChars])
		}
		return nil, fmt.Errorf("%s %s returned %s %s: %s", vendor, name, strconv.Itoa(resp.StatusCode), reason, text)
	}
	if readErr != nil || len(body) > maxReportBytes {
		return nil, errors.New("error decoding response body")
	}
	return body, nil
}

func repeatedPage(seen map[string]bool, name, page string) error {
	if seen[page] {
		return fmt.Errorf("%s %s returned a next page it already sent", vendor, name)
	}
	seen[page] = true
	return nil
}

func (o *Official) costReport(ctx context.Context, key, start string) ([]Bucket, error) {
	if c := o.lookup(&o.report, start, reportTTL); c != nil {
		return c.buckets, nil
	}
	base := reportURL + "?starting_at=" + escape(start) + "&bucket_width=1d"
	var buckets []Bucket
	var page *string
	seen := map[string]bool{}
	for {
		raw, err := o.get(ctx, "cost_report", withPage(base, page), key, "", reportTimeout, 0)
		if err != nil {
			return nil, err
		}
		var got struct {
			Data     []Bucket `json:"data"`
			HasMore  *bool    `json:"has_more"`
			NextPage *string  `json:"next_page"`
		}
		if serdejson.Unmarshal(raw, &got) != nil {
			return nil, errors.New("error decoding response body")
		}
		buckets = append(buckets, got.Data...)
		if got.HasMore == nil || !*got.HasMore || got.NextPage == nil {
			break
		}
		if err := repeatedPage(seen, "cost_report", *got.NextPage); err != nil {
			return nil, err
		}
		page = got.NextPage
	}
	return o.keep(&o.report, &cached{startedAt: start, buckets: buckets}).buckets, nil
}

func (o *Official) analyticsCost(ctx context.Context, key, start, end string) ([]Bucket, *string, error) {
	if c := o.lookup(&o.analytics, start, analyticsTTL); c != nil {
		return c.buckets, c.refreshed, nil
	}
	base := analyticsURL + "?starting_at=" + escape(start) + "&ending_at=" + escape(end) + "&time_bucket_width=1h&order_by=time&order=asc&limit=200"
	var buckets []Bucket
	var page, refreshed *string
	seen := map[string]bool{}
	for {
		raw, err := o.get(ctx, "analytics/cost", withPage(base, page), key, analyticsBeta, analyticsTimeout, 200)
		if err != nil {
			return nil, nil, err
		}
		var doc any
		if serdejson.Unmarshal(raw, &doc) != nil {
			return nil, nil, errors.New("error decoding response body")
		}
		buckets = append(buckets, analyticsRows(doc)...)
		top, _ := doc.(map[string]any)
		if s, ok := top["data_refreshed_at"].(string); ok {
			refreshed = &s
		}
		next, ok := top["next_page"].(string)
		if more, _ := top["has_more"].(bool); !more || !ok {
			break
		}
		if err := repeatedPage(seen, "analytics/cost", next); err != nil {
			return nil, nil, err
		}
		page = &next
	}
	c := o.keep(&o.analytics, &cached{startedAt: start, buckets: buckets, refreshed: refreshed})
	return c.buckets, c.refreshed, nil
}

func analyticsRows(doc any) []Bucket {
	top, _ := doc.(map[string]any)
	rows, _ := top["data"].([]any)
	var out []Bucket
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		start, okStart := row["starting_at"].(string)
		end, okEnd := row["ending_at"].(string)
		cost, _ := row["cost"].(map[string]any)
		amount, okAmount := cost["amount"].(string)
		if !okStart || !okEnd || !okAmount {
			continue
		}
		entry := Amount{Amount: &amount}
		if c, ok := cost["currency"].(string); ok {
			entry.Currency = &c
		}
		i := 0
		for i < len(out) && out[i].StartingAt != start {
			i++
		}
		if i == len(out) {
			out = append(out, Bucket{StartingAt: start, EndingAt: end})
		}
		out[i].Results = append(out[i].Results, entry)
	}
	return out
}
