package policy

import (
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type InboxEvent struct {
	Kind         string
	AssignmentID *string
	BotID        *string
}

func trimmed(p map[string]any, k string) (string, bool) {
	v, ok := p[k].(string)
	if !ok {
		return "", false
	}
	t := strings.TrimSpace(v)
	return t, t != ""
}

func textOf(p map[string]any, k string) string {
	v, _ := trimmed(p, k)
	return v
}

func compact(v any) string {
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		return ""
	}
	return s
}

func LateReplyMark(p map[string]any) string {
	if late, _ := p["late_reply"].(bool); !late {
		return ""
	}
	if s, ok := trimmed(p, "assignment_status"); ok {
		return fmt.Sprintf("（回覆晚到：先前那則「沒有留下回覆」的補件，交辦現在是 %s）", s)
	}
	return "（回覆晚到：先前那則「沒有留下回覆」的補件）"
}

func IsAssignmentReport(kind string) bool {
	switch kind {
	case "assignment_completed", "assignment_failed", "assignment_noticed":
		return true
	}
	return false
}

func Detail(e InboxEvent, p map[string]any) string {
	switch e.Kind {
	case "bot_request":
		return detailBotRequest(p)
	case "approval_requested":
		return detailApproval(p)
	case "incident_opened", "incident_resolved":
		return detailIncident(p)
	case "health_changed":
		return detailHealth(p)
	}
	return detailGeneric(e, p)
}

func detailBotRequest(p map[string]any) string {
	from := textOf(p, "from_name")
	fromID := textOf(p, "from_bot_id")
	verified := ""
	if verifiedFlag, _ := p["sender_verified"].(bool); !verifiedFlag {
		verified = "（來源未以 bot token 驗證）"
	}
	quiet, quietOK := p["quiet_reason"].(string)
	reply := ""
	replyTo, replyOK := trimmed(p, "reply_to")
	switch {
	case quietOK && replyOK:
		reply = fmt.Sprintf("（回覆 %s）", replyTo)
	case quietOK && quiet == "ack" && !replyOK:
		reply = "（寄件端標 ack）"
	}
	return fmt.Sprintf(" from=%s（%s）%s%s\n  內容：%s\n", from, fromID, verified, reply, Snippet(textOf(p, "text"), 1500))
}

func detailApproval(p map[string]any) string {
	unverified := ""
	if flag, _ := p["requester_unverified"].(bool); flag {
		unverified = "（申請者未以 bot token 驗證）"
	}
	return fmt.Sprintf(" approval=%s requester=%s%s purpose=%s commit=%s\n  範圍：%s\n  理由：%s\n",
		textOf(p, "id"),
		textOf(p, "requester"),
		unverified,
		textOf(p, "purpose"),
		textOf(p, "target_commit"),
		Snippet(textOf(p, "scope"), 600),
		Snippet(textOf(p, "request_reason"), 600),
	)
}

func detailIncident(p map[string]any) string {
	i, _ := p["incident"].(map[string]any)
	field := func(k string) string {
		v, _ := i[k].(string)
		return v
	}
	detail := ""
	if d, ok := i["detail"]; ok {
		detail = compact(d)
	}
	return fmt.Sprintf(" incident=%s %s／%s severity=%s\n  內容：%s\n", field("id"), field("kind"), field("resource"), field("severity"), Snippet(detail, 600))
}

func detailHealth(p map[string]any) string {
	return fmt.Sprintf(" 總體=%s 巡檢=%s 協調者=%s 系統=%s\n",
		pointerStr(p, "status"),
		pointerStr(p, "manager_health", "status"),
		pointerStr(p, "responder_health", "status"),
		pointerStr(p, "system_health", "status"),
	)
}

func pointerStr(p map[string]any, path ...string) string {
	var cur any = p
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return "?"
		}
		cur = m[k]
	}
	s, ok := cur.(string)
	if !ok {
		return "?"
	}
	return s
}

var genericFields = [...]struct{ key, label string }{
	{"text", "內容"},
	{"question", "問題"},
	{"answer", "回答"},
	{"why", "原因"},
	{"reason", "原因"},
	{"message", "說明"},
	{"detail", "細節"},
	{"action", "處理"},
	{"hint", "下一步"},
	{"note", "備註"},
}

func detailGeneric(e InboxEvent, p map[string]any) string {
	var out strings.Builder
	for _, f := range genericFields {
		if v, ok := trimmed(p, f.key); ok {
			fmt.Fprintf(&out, "\n  %s：%s", f.label, Snippet(v, 600))
		}
	}
	if _, ok := trimmed(p, "action"); !ok {
		if n, ok := p["next"].(map[string]any); ok {
			action, ok := n["action"].(string)
			if !ok {
				action = "?"
			}
			role := ""
			if r, ok := n["role"].(string); ok {
				role = fmt.Sprintf("（%s）", r)
			}
			hint, _ := n["hint"].(string)
			fmt.Fprintf(&out, "\n  下一步：%s%s：%s", action, role, Snippet(hint, 300))
		}
	}
	if out.Len() == 0 {
		fmt.Fprintf(&out, "\n  內容：%s", Snippet(compact(p), 600))
	}
	assignment := ""
	if e.AssignmentID != nil {
		assignment = " assignment=" + *e.AssignmentID
	}
	bot := ""
	if e.BotID != nil {
		bot = " bot=" + *e.BotID
	}
	mission := ""
	if m, ok := trimmed(p, "mission_id"); ok {
		mission = " mission=" + m
	}
	return assignment + bot + mission + out.String() + "\n"
}

func Snippet(s string, max int) string {
	t := strings.TrimSpace(s)
	if t == "" || t == "null" || t == "{}" {
		return "（空）"
	}
	runes := []rune(t)
	if len(runes) <= max {
		return t
	}
	return string(runes[:max]) + "…"
}
