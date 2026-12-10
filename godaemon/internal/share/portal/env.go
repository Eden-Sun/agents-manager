package portal

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type SendKind int

const (
	SendAccepted SendKind = iota
	SendNotFound
	SendConflict
	SendFailed
)

type SendOutcome struct {
	Kind      SendKind
	MessageID string
	Delivery  string
	Detail    string
}

type AttachCheck int

const (
	AttachUnavailable AttachCheck = iota
	AttachAllPresent
	AttachMissing
)

type Env interface {
	ShareBaseURL(ctx context.Context) *string
	ShareStatus(ctx context.Context, botID string) string
	StorageFull(ctx context.Context, botID string) (bool, error)
	CheckAttachments(ctx context.Context, botID string, names []string) AttachCheck
	SendShareMessage(ctx context.Context, botID, composed, crid, token string) SendOutcome
}

type Locks interface {
	LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error)
}

type Bus interface {
	Subscribe() *eventbus.Receiver[eventbus.WsEvent]
}

type Deps struct {
	Store *db.CoreStore
	Locks Locks
	Bus   Bus
	Env   Env
	Page  func(ctx context.Context) ([]byte, string, bool)
}

func (d Deps) wired() bool { return d.Store != nil && d.Locks != nil && d.Env != nil }

type SiteAttachments struct {
	Store *db.CoreStore
	Sites admin.SiteEnv
}

func (a SiteAttachments) CheckAttachments(ctx context.Context, botID string, names []string) AttachCheck {
	if a.Store == nil || a.Sites == nil {
		return AttachUnavailable
	}
	site, err := admin.Resolve(ctx, a.Sites, botID)
	switch {
	case errors.Is(err, admin.ErrNotShareBot):
	case err != nil:
		return AttachUnavailable
	case site.Remote != nil && len(names) > 0:
		found, err := site.Remote.InboxHas(ctx, names)
		if err != nil {
			slog.Warn("share attachment check on the remote host failed", "bot", botID, "error", err)
			return AttachUnavailable
		}
		if len(found) != len(names) {
			return AttachMissing
		}
		for _, f := range found {
			if !f {
				return AttachMissing
			}
		}
		return AttachAllPresent
	}
	for _, n := range names {
		if !a.localHas(ctx, botID, n) {
			return AttachMissing
		}
	}
	return AttachAllPresent
}

func (a SiteAttachments) localHas(ctx context.Context, botID, name string) bool {
	var ws *string
	if err := a.Store.Read(func(q db.CoreConn) error {
		v, err := db.ShareWorkspace(ctx, q, botID)
		ws = v
		return err
	}); err != nil || ws == nil {
		return false
	}
	return boundFileExists(*ws, name)
}
