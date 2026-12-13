package prompt

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type PaneRead struct {
	PaneID    string
	Source    string
	Text      string
	Truncated bool
}

type Client interface {
	Fence() ports.HostFence
	PaneRead(ctx context.Context, pane, source string, lines uint32) (PaneRead, error)
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
	PaneSendKeys(ctx context.Context, pane string, keys []string) error
	PaneSendText(ctx context.Context, pane, text string) error
	AgentGet(ctx context.Context, target string) (*herdr.AgentInfo, error)
	AgentSendKeys(ctx context.Context, target string, keys []string) error
}

type Hosts interface {
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Runs interface {
	ClientForRun(ctx context.Context, run db.Run) (Client, error)
	PaneTargetStale(ctx context.Context, c Client, run db.Run) bool
}

var ErrMissingDeps = errors.New("prompt：必要依賴是 nil")

func paneSettle(d time.Duration, fast bool) time.Duration {
	if fast && d > 10*time.Millisecond {
		return 10 * time.Millisecond
	}
	return d
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func queryRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return err
	}
	return rows.Close()
}
