package triageledger

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Store interface {
	Read(fn func(q db.CoreConn) error) error
	Write(ctx context.Context, fn func(q db.CoreConn) error) error
}
