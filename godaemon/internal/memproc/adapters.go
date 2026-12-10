package memproc

import (
	"context"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	MemstatLoopName = "memstat"
	SampleEvery     = 15 * time.Second
	localHostName   = "local"
)

type HostStatusSource interface {
	HostNames(ctx context.Context) []string
	Connected(name string) (connected, known bool)
}

type HostList struct {
	Source HostStatusSource
}

func (h HostList) Hosts(ctx context.Context) []HostEntry {
	names := append([]string(nil), h.Source.HostNames(ctx)...)
	sort.SliceStable(names, func(i, j int) bool {
		li, lj := names[i] == localHostName, names[j] == localHostName
		if li != lj {
			return li
		}
		return names[i] < names[j]
	})
	out := make([]HostEntry, 0, len(names))
	for _, n := range names {
		connected, known := h.Source.Connected(n)
		if !known {
			continue
		}
		out = append(out, HostEntry{Name: n, Connected: connected})
	}
	return out
}

type BotReader interface {
	Read(fn func(db.CoreConn) error) error
}

type DBBots struct {
	DB BotReader
}

func (d DBBots) BotRef(ctx context.Context, botID string) (BotRef, bool, error) {
	var bot *db.Bot
	err := d.DB.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](ctx, q, botID)
		bot = b
		return err
	})
	if err != nil || bot == nil {
		return BotRef{}, false, err
	}
	return BotRef{Name: bot.Name, ProjectID: bot.ProjectID, Deleted: bot.DeletedAt != nil}, true, nil
}

type MemstatLoop struct {
	Svc *Service
}

func NewMemstatLoop(svc *Service) *MemstatLoop { return &MemstatLoop{Svc: svc} }

func (l *MemstatLoop) Run(ctx context.Context) {
	l.Svc.Poll(ctx, SampleEvery, func(snap MemSnapshot) {
		if l.Svc.Emit != nil {
			l.Svc.Emit(ctx, snap)
		}
	})
}
