package localslash

import (
	"context"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	boxEmptyReason = "not_proven_submitted"
	completeWhy    = "Claude 本機 slash 指令不會回覆"
)

var claudeLocal = map[string]bool{
	"cost": true, "usage": true, "stats": true, "status": true, "context": true,
	"help": true, "doctor": true, "release-notes": true, "config": true, "settings": true, "theme": true,
	"vim": true, "permissions": true, "mcp": true, "agents": true, "hooks": true, "memory": true,
	"ide": true, "export": true, "terminal-setup": true, "privacy-settings": true, "output-style": true,
	"add-dir": true, "keybindings": true, "plugin": true, "plugins": true, "skills": true, "todos": true,
	"tasks": true, "bashes": true, "sandbox": true, "copy": true, "rename": true, "color": true,
	"upgrade": true, "feedback": true, "bug": true,
}

func Claude(kind, text string) (string, bool) {
	if kinds.Harness(kind) != "claude" {
		return "", false
	}
	t := strings.TrimSpace(text)
	if strings.ContainsAny(t, "\r\n") {
		return "", false
	}
	fields := strings.Fields(t)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", false
	}
	name := fields[0][1:]
	if name == "remote-control" {
		if len(fields) == 1 {
			return "/remote-control", true
		}
		if len(fields) == 2 && strings.EqualFold(fields[1], "off") {
			return "/remote-control", true
		}
		return "", false
	}
	if !claudeLocal[name] {
		return "", false
	}
	return "/" + name, true
}

func Ran(d delivery.Delivered, err error) bool {
	if err != nil {
		return false
	}
	switch d.Kind {
	case delivery.Submitted, delivery.Handed, delivery.Unverified:
		return true
	case delivery.Unproven:
		return d.Reason == boxEmptyReason
	case delivery.DeliveredNone, delivery.NotAttempted:
	}
	return false
}

func Record(d delivery.Delivered, cmd, run string) (stop.DeliveryRecord, string) {
	rec, outcome := stop.DeliveryRecord{Stored: "ok", LocalCommand: cmd, LocalRun: run}, "unverified"
	if d.Kind == delivery.Submitted {
		rec.Verified, outcome = true, "ok"
	}
	return rec, outcome
}

func DoneNote(cmd string) string {
	return fmt.Sprintf("已送出 Claude 本機指令 %s：這類指令不會有回覆，回合直接結束；執行結果請看終端畫面。", cmd)
}

func UnknownNote(cmd string, d delivery.Delivered, err error) string {
	why := d.Reason
	if err != nil {
		why = err.Error()
	}
	if why == "" {
		why = "沒有證據"
	}
	return fmt.Sprintf("Claude 本機指令 %s 送出後無法確認是否已執行（%s）：回合先收掉、不自動重送；請看終端畫面確認，必要時再送一次。", cmd, why)
}

func Complete(ctx context.Context, store *db.CoreStore, turn ports.TurnID, run, note string) (*db.Message, error) {
	var added *db.Message
	err := store.Write(ctx, func(q db.CoreConn) error {
		t, err := db.Fetch[db.Turn](ctx, q, string(turn))
		if err != nil || t == nil || t.RunID == nil || *t.RunID != run {
			return err
		}
		out, err := turnctl.SetStatusOn(ctx, q, t.ID, "in_flight", "completed", completeWhy)
		if err != nil || out.Kind != turnctl.Applied {
			return err
		}
		id := string(turn)
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: t.ConversationID, TurnID: &id, Role: "system", Content: note, Source: "system"})
		if err != nil {
			return err
		}
		added = &m
		return nil
	})
	return added, err
}
