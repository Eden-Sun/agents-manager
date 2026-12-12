package resetsnooze

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

var SnoozeHours = webpush.SnoozeHours

type Store struct {
	FS  ports.LocalFS
	Dir string
}

var _ webpush.ResetSnoozeReader = Store{}

func (s Store) files() webpush.ResetSnooze { return webpush.ResetSnooze{FS: s.FS, DataDir: s.Dir} }

func (s Store) Load(ctx context.Context, now time.Time) map[string]string {
	return s.files().Load(ctx, now)
}

func (s Store) SnoozedUntil(ctx context.Context, key string, now time.Time) (string, bool) {
	return s.files().SnoozedUntil(ctx, key, now)
}

func (s Store) SnoozedKeys(ctx context.Context, now time.Time) map[string]bool {
	return s.files().SnoozedKeys(ctx, now)
}

func (s Store) Set(ctx context.Context, key string, until, now time.Time) (string, error) {
	return s.files().Set(ctx, key, until, now)
}

func (s Store) Clear(ctx context.Context, key string, now time.Time) (bool, error) {
	return s.files().Clear(ctx, key, now)
}

func (s Store) Annotate(ctx context.Context, snap map[string]any, now time.Time) {
	live := s.Load(ctx, now)
	if len(live) == 0 {
		return
	}
	kinds, ok := snap["kinds"].(map[string]any)
	if !ok {
		return
	}
	for key, until := range live {
		if cell, ok := kinds[key].(map[string]any); ok {
			cell["reset_offer_snoozed_until"] = until
		}
	}
}
