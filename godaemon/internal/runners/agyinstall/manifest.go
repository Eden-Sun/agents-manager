package agyinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
)

const downloadPrefix = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"

var referencePlatforms = []string{"linux_amd64", "darwin_arm64"}

type Manifest struct {
	Version string
	URL     string
	SHA512  string
}

func safeToken(s, extra string) bool {
	if s == "" || len(s) > 300 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.ContainsRune(extra, c)) {
			return false
		}
	}
	return true
}

func isHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func ParseManifest(raw string) (Manifest, error) {
	var v any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &v); err != nil {
		return Manifest{}, fmt.Errorf("manifest 不是 JSON：%w", err)
	}
	obj, _ := v.(map[string]any)
	got := map[string]string{}
	for _, k := range []string{"version", "url", "sha512"} {
		s, _ := obj[k].(string)
		if s = strings.TrimSpace(s); s == "" {
			return Manifest{}, fmt.Errorf("manifest 缺 `%s`", k)
		}
		got[k] = s
	}
	version, url, sha := got["version"], got["url"], got["sha512"]
	if !safeToken(version, ".-") || version[0] < '0' || version[0] > '9' {
		return Manifest{}, errors.New("manifest 的 version 看不懂：" + version)
	}
	if !strings.HasPrefix(url, downloadPrefix) || !safeToken(url, ":/._-~") {
		return Manifest{}, errors.New("manifest 的 url 不在官方儲存桶：" + url)
	}
	if len(sha) != 128 || !isHex(sha) {
		return Manifest{}, errors.New("manifest 的 sha512 不是 128 位十六進位")
	}
	return Manifest{Version: version, URL: url, SHA512: strings.ToLower(sha)}, nil
}

func LatestVersion(ctx context.Context, env Env) (string, error) {
	best, found := "", false
	var failures []string
	for _, platform := range referencePlatforms {
		raw, err := env.Manifest(ctx, platform)
		var m Manifest
		if err == nil {
			m, err = ParseManifest(raw)
		}
		if err != nil {
			failures = append(failures, platform+"："+err.Error())
			continue
		}
		if !found || cliupdate.CompareVersions(m.Version, best) < 0 {
			best, found = m.Version, true
		}
	}
	if !found {
		return "", errors.New(strings.Join(failures, "；"))
	}
	return best, nil
}
