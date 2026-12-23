package releasetriagecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var agyReferencePlatforms = []string{"linux_amd64", "darwin_arm64"}

type manifest struct {
	Version string
	URL     string
	SHA512  string
}

func safeToken(s, extra string) bool {
	if s == "" || len(s) > 300 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte(extra, c) >= 0 {
			continue
		}
		return false
	}
	return true
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseManifest(raw string) (manifest, error) {
	var generic any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &generic); err != nil {
		return manifest{}, fmt.Errorf("manifest 不是 JSON：%v", err)
	}
	obj, _ := generic.(map[string]any)
	field := func(k string) (string, error) {
		s, _ := obj[k].(string)
		s = strings.TrimSpace(s)
		if s == "" {
			return "", fmt.Errorf("manifest 缺 `%s`", k)
		}
		return s, nil
	}
	version, err := field("version")
	if err != nil {
		return manifest{}, err
	}
	url, err := field("url")
	if err != nil {
		return manifest{}, err
	}
	sha, err := field("sha512")
	if err != nil {
		return manifest{}, err
	}
	if !safeToken(version, ".-") || !(version[0] >= '0' && version[0] <= '9') {
		return manifest{}, fmt.Errorf("manifest 的 version 看不懂：%s", version)
	}
	if !strings.HasPrefix(url, agyDownloadPrefix) || !safeToken(url, ":/._-~") {
		return manifest{}, fmt.Errorf("manifest 的 url 不在官方儲存桶：%s", url)
	}
	if len(sha) != 128 || !isHex(sha) {
		return manifest{}, errors.New("manifest 的 sha512 不是 128 位十六進位")
	}
	return manifest{Version: version, URL: url, SHA512: strings.ToLower(sha)}, nil
}

func fetchManifest(c HTTPClient, platform string) (string, error) {
	resp, err := c.Get(agyManifestBase+"/"+platform+".json", false)
	if err != nil {
		return "", fmt.Errorf("讀不到官方 manifest：%w", err)
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status > 299 {
		return "", fmt.Errorf("官方 manifest 回 %d", resp.Status)
	}
	b, err := readCapped(resp.Body, maxSourceBytes)
	if err != nil {
		return "", fmt.Errorf("讀官方 manifest 失敗：%w", err)
	}
	return string(b), nil
}

func latestAgyVersion(c HTTPClient) (string, error) {
	var versions []string
	var errs []string
	for _, p := range agyReferencePlatforms {
		raw, err := fetchManifest(c, p)
		if err == nil {
			var m manifest
			if m, err = parseManifest(raw); err == nil {
				versions = append(versions, m.Version)
				continue
			}
		}
		errs = append(errs, p+"："+err.Error())
	}
	if len(versions) == 0 {
		return "", errors.New(strings.Join(errs, "；"))
	}
	best := versions[0]
	for _, v := range versions[1:] {
		if cmpVer(parseVer(v), parseVer(best)) < 0 {
			best = v
		}
	}
	return best, nil
}
