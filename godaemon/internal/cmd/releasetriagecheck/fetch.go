package releasetriagecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func codexReleasesToMD(raw string) (string, error) {
	var generic any
	if err := json.Unmarshal([]byte(raw), &generic); err != nil {
		return "", fmt.Errorf("讀 releases 失敗：%v", err)
	}
	arr, ok := generic.([]any)
	if !ok {
		return "", errors.New("releases 不是陣列")
	}
	var b strings.Builder
	for _, item := range arr {
		r, _ := item.(map[string]any)
		if isTrue(r, "draft") || isTrue(r, "prerelease") {
			continue
		}
		tag := str(r, "tag_name")
		for strings.HasPrefix(tag, "rust-") {
			tag = strings.TrimPrefix(tag, "rust-")
		}
		ver, ok := versionString(tag)
		if !ok {
			continue
		}
		if strings.Contains(strings.TrimLeft(tag, "v"), "-") {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", ver, strings.TrimSpace(str(r, "body")))
	}
	if b.Len() == 0 {
		return "", errors.New("releases 裡沒有正式版")
	}
	return b.String(), nil
}

func isTrue(m map[string]any, k string) bool {
	v, _ := m[k].(bool)
	return v
}

func str(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}

func codexLatest(releasesMD string) (string, error) {
	var best string
	var bestV ver
	found := false
	for _, s := range parseChangelog(releasesMD) {
		v := parseVer(s.Version)
		if !found || cmpVer(v, bestV) >= 0 {
			best, bestV, found = s.Version, v, true
		}
	}
	if !found {
		return "", errors.New("GitHub releases 裡沒有正式版")
	}
	return best, nil
}

func herdrLatest(releasesJSON string) (string, error) {
	md, err := codexReleasesToMD(releasesJSON)
	if err != nil {
		return "", err
	}
	return codexLatest(md)
}

func npmLatest(raw string) (string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return "", fmt.Errorf("讀 npm registry 回應失敗：%v", err)
	}
	v, ok := m["version"].(string)
	if !ok {
		return "", errors.New("npm registry 回應沒有 version")
	}
	out, ok := versionString(v)
	if !ok {
		return "", fmt.Errorf("npm registry 的 version 看不懂：「%s」", v)
	}
	return out, nil
}

func grokLatest(body string) (string, error) {
	t := strings.TrimSpace(body)
	oneToken := t != "" && len(strings.Fields(t)) == 1
	if v, ok := versionString(t); ok && oneToken && strings.Contains(v, ".") && v == strings.TrimLeft(t, "v") {
		return v, nil
	}
	head := []rune(t)
	if len(head) > 60 {
		head = head[:60]
	}
	return "", fmt.Errorf("grok 的 stable 指標看不懂：「%s」", string(head))
}

func fetchLatest(c HTTPClient, kind string, delays []time.Duration) (string, error) {
	if kind == "agy" {
		v, err := latestAgyVersion(c)
		if err != nil {
			return "", fmt.Errorf("讀不到官方 manifest：%w", err)
		}
		return v, nil
	}
	var url string
	switch kind {
	case "claude":
		url = npmClaudeLatestURL
	case "codex":
		url = codexReleasesAPI
	case "herdr":
		url = herdrReleasesAPI
	case "grok":
		url = grokStableURL
	default:
		return "", fmt.Errorf("%s 沒有上游版本來源", kind)
	}
	resp, err := sendGetWithRetry(c, url, kind+" 上游版本", false, delays)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status > 299 {
		return "", fmt.Errorf("%s 上游版本回 HTTP %d", kind, resp.Status)
	}
	raw, err := readCapped(resp.Body, maxSourceBytes)
	if err != nil {
		return "", fmt.Errorf("讀 %s 上游版本回應失敗：%w", kind, err)
	}
	switch kind {
	case "claude":
		return npmLatest(string(raw))
	case "grok":
		return grokLatest(string(raw))
	default:
		return herdrLatest(string(raw))
	}
}

func fetchFeed(c HTTPClient, kind string, src FeedSource, delays []time.Duration) (string, error) {
	if kind == "agy" || kind == "grok" {
		return fetchPinnedFeed(c, kind, src, delays)
	}
	url, isCodex, ok := feedURL(kind)
	if !ok {
		return "", fmt.Errorf("%s 沒有 changelog 來源", kind)
	}
	resp, err := sendGetWithRetry(c, url, "CHANGELOG", false, delays)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status > 299 {
		return "", fmt.Errorf("抓 CHANGELOG 失敗：HTTP %d", resp.Status)
	}
	raw, err := readCapped(resp.Body, maxSourceBytes)
	if err != nil {
		return "", fmt.Errorf("讀 CHANGELOG 失敗：%w", err)
	}
	if isCodex {
		return codexReleasesToMD(string(raw))
	}
	return string(raw), nil
}

func fetchPinnedFeed(c HTTPClient, kind string, src FeedSource, delays []time.Duration) (string, error) {
	switch kind {
	case "agy":
		md, err := getPinned(c, src.Allowed, src.AgyChangelog, maxFeedBytes, "agy CHANGELOG.md", delays)
		if err == nil && len(parseChangelog(md)) > 0 {
			return md, nil
		}
		first := err
		if first == nil {
			first = errors.New("agy CHANGELOG.md 格式無法解析")
		}
		raw, second := getPinned(c, src.Allowed, src.AgyReleases, maxFeedBytes, "agy releases", delays)
		if second != nil {
			return "", fmt.Errorf("%w；備援也失敗：%v", first, second)
		}
		return codexReleasesToMD(raw)
	case "grok":
		pointer, err := getPinned(c, src.Allowed, src.GrokStable, maxPointerBytes, "grok stable 指標", delays)
		if err != nil {
			return "", err
		}
		version, err := grokLatest(pointer)
		if err != nil {
			return "", err
		}
		url, err := grokFeedURL(src.GrokBase, version)
		if err != nil {
			return "", err
		}
		return getPinned(c, src.Allowed, url, maxFeedBytes, "grok changelog", delays)
	}
	return "", fmt.Errorf("%s 不走這個抓取路徑", kind)
}

func releaseSections(c HTTPClient, src FeedSource, url, to string, delays []time.Duration) ([]Section, error) {
	raw, err := getPinned(c, src.Allowed, url, maxFeedBytes, "GitHub Releases 備援", delays)
	if err != nil {
		return nil, err
	}
	md, err := codexReleasesToMD(raw)
	if err != nil {
		return nil, err
	}
	all := codexSections(md)
	if len(pickSections(all, nil, to)) == 0 {
		return nil, fmt.Errorf("GitHub Releases 裡沒有 %s 這一版的段落", to)
	}
	return all, nil
}

func targetSections(c HTTPClient, kind string, primary string, primaryErr error, src FeedSource, to string, delays []time.Duration) ([]Section, error) {
	var all []Section
	if primaryErr == nil {
		all = sourceSections(kind, primary)
	}
	if len(pickSections(all, nil, to)) > 0 {
		return all, nil
	}
	if official, ok := releasesURL(kind); ok {
		url := official
		pinned := src
		pinned.Allowed = append([]string(nil), src.Allowed...)
		if kind == "agy" {
			url = src.AgyReleases
		} else {
			pinned.Allowed = append(pinned.Allowed, official)
		}
		sections, err := releaseSections(c, pinned, url, to, delays)
		if err != nil {
			return nil, fmt.Errorf("CHANGELOG 缺少 %s 或抓取／解析失敗；備援也失敗：%w", to, err)
		}
		return sections, nil
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fmt.Errorf("CHANGELOG 裡沒有 %s 這一版的段落", to)
}
