package quota

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const CreditExpiryAction = "只是通知（每張券只推一次）：請把這句話轉告使用者；daemon 不會替使用者用掉重置券。"

type InboxCreditAlerts struct {
	Store *db.CoreStore
}

func (a InboxCreditAlerts) PushCreditExpiring(ctx context.Context, eventKey, key, text string) (bool, error) {
	payload := supervisorinbox.OpsAlertPayload("codex_reset_credit_expiring", key, map[string]any{}, text, CreditExpiryAction)
	_, ok, err := supervisorinbox.PushOpsAlert(ctx, a.Store, eventKey, nil, payload)
	return ok, err
}
