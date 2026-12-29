package introline

import (
	"slices"
	"time"
)

const (
	Cue     = "請只說嗨。"
	CueLate = 4 * time.Second
)

var cueHeard = []string{"请只说嗨", "请指出嗨", "请直说嗨"}

func IsCue(text string) bool {
	return slices.Contains(cueHeard, string(plain(text)))
}
