package anthropic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	modelsURL     = "https://" + OfficialHost + "/v1/models?limit=1000"
	modelsTimeout = 30 * time.Second
	modelsMaxBody = 8 << 20
	apiVersion    = "2023-06-01"
)

type ModelsClient struct {
	HTTP ports.APIHTTPPort
}

func (c ModelsClient) ModelsPage(ctx context.Context, key string, after *string) (any, error) {
	target := modelsURL
	if after != nil {
		target += "&after_id=" + url.QueryEscape(*after)
	}
	limited, cancel := context.WithTimeout(ctx, modelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(limited, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("models 請求建立失敗")
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", apiVersion)
	res, err := c.HTTP.RoundTrip(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("models 請求失敗：%w", err)
	}
	if res.Body == nil {
		return nil, errors.New("models 回應不是 JSON")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fmt.Errorf("models API 回 HTTP %d", res.StatusCode)
	}
	raw, err := httpx.ReadCapped(res.Body, modelsMaxBody)
	if err != nil {
		return nil, errors.New("models 回應不是 JSON")
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil, errors.New("models 回應不是 JSON")
	}
	return v, nil
}
