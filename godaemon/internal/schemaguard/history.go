package schemaguard

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type Pin struct {
	Version     int64
	Fingerprint string
}

var pinRE = regexp.MustCompile(`\(\s*(\d+)\s*,\s*"([0-9a-f]+)"\s*\)`)

const historyStart = "pub const SCHEMA_HISTORY: &[(i64, &str)] = &["

func ParseHistory(src string) ([]Pin, error) {
	_, body, found := strings.Cut(src, historyStart)
	if !found {
		return nil, fmt.Errorf("找不到 SCHEMA_HISTORY")
	}
	block, _, found := strings.Cut(body, "\n];")
	if !found {
		return nil, fmt.Errorf("SCHEMA_HISTORY 沒有結尾 `];`")
	}
	var pins []Pin
	for _, m := range pinRE.FindAllStringSubmatch(block, -1) {
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil, err
		}
		pins = append(pins, Pin{Version: v, Fingerprint: m[2]})
	}
	if len(pins) == 0 {
		return nil, fmt.Errorf("SCHEMA_HISTORY 是空的")
	}
	for i := 1; i < len(pins); i++ {
		if pins[i].Version != pins[i-1].Version+1 {
			return nil, fmt.Errorf("SCHEMA_HISTORY 的版本號要逐一往上加：%d 後面接了 %d", pins[i-1].Version, pins[i].Version)
		}
	}
	return pins, nil
}
