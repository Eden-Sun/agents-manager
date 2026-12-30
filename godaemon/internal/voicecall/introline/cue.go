package introline

import (
	"slices"
	"strings"
	"time"
)

const (
	Cue     = "請跟使用者打個招呼。"
	CueLate = 4 * time.Second
)

var cueHeard = []string{"请跟使用者打个招呼"}

func IsCue(text string) bool {
	return slices.Contains(cueHeard, string(plain(text)))
}

func HoldsMore(text string) bool {
	got := string(plain(text))
	return !IsCue(text) && slices.ContainsFunc(cueHeard, func(heard string) bool { return strings.Contains(got, heard) })
}

func Short(text string) bool { return len(plain(text)) <= 2*len(plain(Cue)) }
