package herdrupgrade

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrrecovery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const noTaskTitle = "（沒有任務標題）"

func sameVersion(a, b string) bool {
	va, okA := triageledger.ParseVersion(a)
	vb, okB := triageledger.ParseVersion(b)
	return okA == okB && slices.Equal(va, vb)
}

func debugDuration(d time.Duration) string {
	unit, suffix := time.Nanosecond, "ns"
	switch {
	case d >= time.Second:
		unit, suffix = time.Second, "s"
	case d >= time.Millisecond:
		unit, suffix = time.Millisecond, "ms"
	case d >= time.Microsecond:
		unit, suffix = time.Microsecond, "µs"
	}
	return strconv.FormatFloat(float64(d)/float64(unit), 'f', -1, 64) + suffix
}

func debugList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func debugResult(value string, err error) string {
	if err != nil {
		return "Err(" + strconv.Quote(err.Error()) + ")"
	}
	return "Ok(" + value + ")"
}

func supportedProtocols() string {
	var out []string
	for p := uint32(0); p < 256; p++ {
		if herdr.ProtocolSupported(p) {
			out = append(out, strconv.FormatUint(uint64(p), 10))
		}
	}
	return "[" + strings.Join(out, ", ") + "]"
}

type parentGroup struct {
	parent string
	kids   []herdrrecovery.LostChild
}

func groupByParent(kids []herdrrecovery.LostChild) []parentGroup {
	var out []parentGroup
	for _, k := range kids {
		if k.ParentBotID == nil {
			continue
		}
		i := slices.IndexFunc(out, func(g parentGroup) bool { return g.parent == *k.ParentBotID })
		if i < 0 {
			out = append(out, parentGroup{parent: *k.ParentBotID})
			i = len(out) - 1
		}
		out[i].kids = append(out[i].kids, k)
	}
	return out
}

func ParentNotice(target string, ok bool, kids []herdrrecovery.LostChild) string {
	head := fmt.Sprintf("[系統] herdr 更新到 %s 沒成功、已換回舊版，herdr server 重啟過；你已用原對話接回。", target)
	if ok {
		head = fmt.Sprintf("[系統] herdr 已更新到 %s，herdr server 重啟過一次；你已用原對話接回。", target)
	}
	var b strings.Builder
	b.WriteString(head + "\n你開的子 agent 都隨 pane 一起結束了（daemon 無法替你重建）：\n")
	for _, k := range kids {
		title := noTaskTitle
		if k.Title != nil && strings.TrimSpace(*k.Title) != "" {
			title = *k.Title
		}
		fmt.Fprintf(&b, "- %s：%s\n", k.Name, title)
	}
	b.WriteString("請檢查它們的 worktree／分支，視需要用 herdr 重開（可 fork 原 session 接續）。")
	return b.String()
}

func rollbackFailedNotice(host string, kids []herdrrecovery.LostChild) string {
	lines := make([]string, len(kids))
	for i, k := range kids {
		title := noTaskTitle
		if k.Title != nil {
			title = *k.Title
		}
		lines[i] = fmt.Sprintf("- %s：%s", k.Name, title)
	}
	return fmt.Sprintf("[系統] herdr 更新與回滾失敗，請先檢查主機 %s 的 server 與 binary。\n失去的子 agent：\n%s", host, strings.Join(lines, "\n"))
}
