package portal

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type SendKind int

const (
	SendAccepted SendKind = iota
	SendNotFound
	SendConflict
	SendFailed
	SendNotWired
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
	AttachNotWired
)

type Env interface {
	ShareBaseURL(ctx context.Context) *string
	ShareStatus(ctx context.Context, botID string) (string, error)
	StorageFull(ctx context.Context, botID string) (bool, error)
	CheckAttachments(ctx context.Context, botID string, names []string) AttachCheck
	WriteInbox(ctx context.Context, botID, stored string, data []byte) InboxResult
	ListShareFiles(ctx context.Context, botID string, now uint64) ([]ShareFile, ListResult)
	OpenShareFile(ctx context.Context, botID, name string) (*ShareDownload, FileResult)
	SendShareMessage(ctx context.Context, botID, composed, crid, token string) SendOutcome
}

type Locks interface {
	LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error)
}

type Bus interface {
	Subscribe() *eventbus.Receiver[eventbus.WsEvent]
}

type Deps struct {
	Store    *db.CoreStore
	Locks    Locks
	Bus      Bus
	Env      Env
	Embedded func(w http.ResponseWriter, r *http.Request, name string) bool
	SvgCheck func(botID string, files []core.SvgListFile)
	Shutdown <-chan struct{}
}

func (d Deps) wired() bool { return d.Store != nil && d.Locks != nil && d.Env != nil }

type SiteAttachments struct {
	Store   *db.CoreStore
	Sites   admin.SiteEnv
	DataDir string
}

func (a SiteAttachments) CheckAttachments(ctx context.Context, botID string, names []string) AttachCheck {
	if a.Store == nil || a.Sites == nil {
		return AttachUnavailable
	}
	site, err := admin.Resolve(ctx, a.Sites, botID)
	switch {
	case errors.Is(err, admin.ErrNotShareBot):
	case errors.Is(err, admin.ErrNotWired):
		return AttachNotWired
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

func (a SiteAttachments) workspace(ctx context.Context, botID string) (string, bool) {
	var ws *string
	if err := a.Store.Read(func(q db.CoreConn) error {
		v, err := db.ShareWorkspace(ctx, q, botID)
		ws = v
		return err
	}); err != nil || ws == nil {
		return "", false
	}
	return *ws, true
}

func (a SiteAttachments) localHas(ctx context.Context, botID, name string) bool {
	ws, ok := a.workspace(ctx, botID)
	return ok && boundFileExists(ws, name)
}

func (a SiteAttachments) WriteInbox(ctx context.Context, botID, stored string, data []byte) InboxResult {
	if a.Store == nil || a.Sites == nil {
		return InboxUnavailable
	}
	site, err := admin.Resolve(ctx, a.Sites, botID)
	switch {
	case errors.Is(err, admin.ErrNotShareBot):
	case errors.Is(err, admin.ErrNotWired):
		return InboxNotWired
	case err != nil:
		return InboxUnavailable
	case site.Remote != nil:
		raceHit("share_upload_after_site_resolve", botID)
		switch err := site.Remote.InboxWrite(ctx, stored, data, InboxMaxBytes, InboxMaxFiles); {
		case err == nil:
			return InboxWritten
		case errors.Is(err, admin.ErrInboxFull):
			return InboxFull
		default:
			return InboxUnavailable
		}
	}
	ws, ok := a.workspace(ctx, botID)
	if !ok {
		return InboxUnavailable
	}
	return writeLocalInbox(ws, stored, data)
}
