package db

import "context"

type FailDelivery string

const StopTurnReason = "run stopped by user"

const (
	FailKeepDelivery     FailDelivery = "delivery"
	FailDeliveryFailed   FailDelivery = "'failed'"
	FailDeliveryIfUnsure FailDelivery = "CASE WHEN delivery='unknown' THEN 'failed' ELSE delivery END"
)

func FailInFlightTurn(ctx context.Context, q CoreConn, turnID string, delivery FailDelivery) (bool, error) {
	n, err := execN(ctx, q, "UPDATE turns SET status='failed', delivery="+string(delivery)+", completed_at=COALESCE(completed_at, ?) WHERE id=? AND status='in_flight'", Now(), turnID)
	return n > 0, err
}

func ActiveRun(ctx context.Context, q CoreConn, botID string) (*Run, error) {
	return queryFirst[Run](ctx, q, "SELECT "+columnsOf[Run]("")+" FROM runs WHERE bot_id = ? AND state IN ('starting','running','stopping') LIMIT 1", botID)
}

func BotHost(ctx context.Context, q CoreConn, botID string) (string, error) {
	host, err := scalarString(ctx, q, "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?", botID)
	if err != nil || host == nil {
		return "local", err
	}
	return *host, nil
}

func OpenOrUnknownTurns(ctx context.Context, q CoreConn, botID string) ([]Turn, error) {
	return queryRecords[Turn](ctx, q, "SELECT "+columnsOf[Turn]("t")+" FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = ? AND (t.status = 'in_flight' OR t.delivery = 'unknown')", botID)
}
