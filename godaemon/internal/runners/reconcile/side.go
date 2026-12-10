package reconcile

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
)

const sqlPanesFingerprint = `SELECT pane_id || '|' || kind || '|' || COALESCE(owner_bot_id,'') || '|' || COALESCE(project_id,'') || '|' || COALESCE(bound_project_id,'')
                || '|' || COALESCE(purpose,'') || '|' || COALESCE(foreground,'') || '|' || COALESCE(listen_ports,'') || '|' || scratch || '|' || orphaned
                || '|' || COALESCE(label,'') || '|' || COALESCE(workspace_id,'') || '|' || COALESCE(tab_id,'')
           FROM panes WHERE host = ? ORDER BY pane_id`

type Side struct {
	Store  *db.CoreStore
	Events Events
	Live   *panelive.Cache

	mu        sync.Mutex
	announced map[string]uint64
}

var _ PaneSideEffects = (*Side)(nil)

func (s *Side) ClearShellDraft(ctx context.Context, host, paneID string) {
	drafts.ClearShell(ctx, s.Store, s.Events, host, paneID)
}

func (s *Side) ForgetLive(host, paneID string) {
	s.Live.Forget(host, paneID)
}

func (s *Side) AnnounceIfChanged(ctx context.Context, host string) {
	fp, err := s.fingerprint(ctx, host)
	if err != nil {
		return
	}
	s.mu.Lock()
	if s.announced == nil {
		s.announced = map[string]uint64{}
	}
	prev, seen := s.announced[host]
	s.announced[host] = fp
	s.mu.Unlock()
	if seen && prev != fp {
		_ = s.Events.Emit(ctx, "panes_changed", map[string]any{"host": host})
	}
}

func (s *Side) fingerprint(ctx context.Context, host string) (uint64, error) {
	h := fnv.New64a()
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlPanesFingerprint, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		var n [8]byte
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				return err
			}
			binary.LittleEndian.PutUint64(n[:], uint64(len(row)))
			h.Write(n[:])
			h.Write([]byte(row))
		}
		return rows.Err()
	})
	return h.Sum64(), err
}
