package db

import (
	"fmt"
	"slices"
	"strings"
)

var TurnActiveStatuses = []string{"queued", "in_flight"}

type TurnEdge struct {
	From string
	To   string
	By   string
}

var TurnLegalEdges = []TurnEdge{
	{"queued", "in_flight", "queue::flush_queued_locked 認領排隊的那一筆"},
	{"queued", "failed", "空白 prompt 丟棄／交辦撤銷／退避用盡"},
	{"in_flight", "queued", "queue::defer_queued_turn：認領過但還沒打字，放回佇列等下一次"},
	{"in_flight", "completed", "hook 收尾（hookrecv）"},
	{"in_flight", "completed_fallback", "§4.3 終端快照備援（poller）"},
	{"in_flight", "failed", "interrupt／run 結束／stuck watchdog／送達失敗"},
	{"completed_fallback", "completed", "遲到的 hook 把備援關掉的那一筆補上回覆"},
}

func IsTerminalTurnStatus(status string) bool {
	return !slices.Contains(TurnActiveStatuses, status)
}

func IsLegalTurnTransition(from, to string) bool {
	if from == to {
		return true
	}
	for _, e := range TurnLegalEdges {
		if e.From == from && e.To == to {
			return true
		}
	}
	return false
}

func TurnStatusGuardDDL() string {
	allowed := make([]string, 0, len(TurnLegalEdges))
	for _, e := range TurnLegalEdges {
		allowed = append(allowed, fmt.Sprintf("(OLD.status='%s' AND NEW.status='%s')", e.From, e.To))
	}
	return "CREATE TRIGGER IF NOT EXISTS turns_status_transition BEFORE UPDATE OF status ON turns\n" +
		"           WHEN OLD.status IS NOT NEW.status\n" +
		"            AND NOT (" + strings.Join(allowed, "\n                 OR ") + ")\n" +
		"         BEGIN\n" +
		"           SELECT RAISE(ABORT, 'illegal turn status transition');\n" +
		"         END"
}
