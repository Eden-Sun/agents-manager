package poller

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
)

const (
	IdlePolls          uint32 = 20
	IdlePollsSilent    uint32 = 90
	ProgressInterval          = 700 * time.Millisecond
	ProgressMax               = 40 * time.Minute
	ProgressMinGap            = 250 * time.Millisecond
	ProgressStale             = 60 * time.Second
	ProgressBackoffMax        = 30 * time.Second
	StallSecs          uint64 = 12
	NudgeEarlySecs     uint64 = 3
	NudgeGraceSecs     uint64 = 8
	StallRecheck              = 10 * time.Second
	FallbackDelay             = 5 * time.Second
)

func IdleThreshold(saidSomething bool, agentStatus string) uint32 {
	if saidSomething && agentStatus != "working" {
		return IdlePolls
	}
	return IdlePollsSilent
}

func ProgressBackoff(interval time.Duration, failures uint32) time.Duration {
	mult := time.Duration(1) << min(failures, 6)
	scaled := time.Duration(math.MaxInt64)
	if interval <= math.MaxInt64/mult {
		scaled = interval * mult
	}
	return min(scaled, max(ProgressBackoffMax, interval))
}

func ProgressDue(sinceLast *time.Duration, force bool) bool {
	return force || sinceLast == nil || *sinceLast >= ProgressMinGap
}

func StallDeadlineSecs(remote bool) uint64 {
	if remote {
		return StallSecs + uint64(hookrecv.ScanEvery/time.Second)
	}
	return StallSecs
}

var noReplyMarkers = []string{
	"不需回覆", "不用回覆", "不用回复", "不需回复", "不需要回覆", "不需要回复", "no reply needed", "do not reply",
}

func IsNoReplyNotice(prompt string) bool {
	p := strings.TrimSpace(prompt)
	for _, m := range noReplyMarkers {
		if strings.Contains(p, m) {
			return true
		}
	}
	return false
}

func StallReason(hints []string, nudged bool, secs uint64) string {
	head := fmt.Sprintf("agent 在 %d 秒內沒有對訊息作出反應。", secs)
	if nudged {
		head = fmt.Sprintf("%s訊息還留在輸入框沒送出（TUI 忙碌時會把多行文字當成貼上，吞掉最後的 Enter），已嘗試補送一次 Enter，等 %d 秒仍沒有反應。", head, NudgeGraceSecs)
	}
	if len(hints) == 0 {
		return head + "請查看終端分頁。"
	}
	return fmt.Sprintf("%s終端畫面：\n%s\n若該身份使用 macOS Keychain 儲存憑證，透過 ssh 啟動的 herdr 可能讀不到（畫面提示 `security unlock-keychain`）。",
		head, strings.Join(hints, "\n"))
}

var stallNeedles = []string{"not logged in", "/login", "unlock-keychain", "usage limit", "limit"}

func StallHintLines(screen string) []string {
	var out []string
	for _, line := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		hit := false
		for _, n := range stallNeedles {
			if strings.Contains(low, n) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		dup := false
		for _, o := range out {
			if o == t {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, t)
		}
	}
	return out
}
