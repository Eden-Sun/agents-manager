package core

import (
	"context"
	"errors"
)

type ShareFolder struct {
	Kind string
	Name string
	Path string
}

func (f ShareFolder) value() map[string]any {
	if f.Kind == "new" {
		return map[string]any{"kind": "new", "name": f.Name}
	}
	return map[string]any{"kind": "existing", "path": f.Path}
}

type ShareWorkspace struct {
	Workspace     string
	CreatedFolder bool
}

type BotCreation interface {
	OpenAIConfigured(ctx context.Context) (reason string, ok bool)
	KindDisabled(ctx context.Context, host, kind string) bool
	IdentityKind(ctx context.Context, host, name string) (kind string, found bool)
	HostKnown(ctx context.Context, host string) bool
	LatestOpus(ctx context.Context, identity *string) string
	ReserveShareBot(ctx context.Context, host, botID, profile string, folder ShareFolder, replay bool) (ShareWorkspace, error)
	FinishShareBot(ctx context.Context, host, botID string, ws ShareWorkspace, created bool)
	KeepNewRemoteShare(ctx context.Context, botID string)
	AdmitIdentity(host, kind string, identity *string) (release func(), admitted bool)
	RequestIDInConfig(ctx context.Context, requestID string) bool
}

type NewBotCfg struct {
	ID                string
	Kind              string
	Role              *string
	Model             *string
	Effort            *string
	Fast              bool
	Persona           *string
	Args              []string
	Autostart         bool
	InjectHooks       bool
	AutoApprove       bool
	Identity          *string
	Env               map[string]string
	CreateRequestID   *string
	CreateFingerprint *string
	PickName          func(inConfig func(name string) bool) (string, error)
}

type CreatedBot struct {
	Replayed bool
	BotID    string
	Name     string
}

var (
	ErrDuplicateName   = errors.New("duplicate-name")
	ErrUnknownIdentity = errors.New("unknown-identity")
)

type RequestIDReused struct{ BotID string }

func (e *RequestIDReused) Error() string { return "request-id-reused" }
