package turbo

import (
	"context"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const (
	Model           = "fable"
	Kind            = "claude"
	DefaultIdentity = "default"
)

const (
	ReasonOff        = "off"
	ReasonKind       = "kind"
	ReasonSupervisor = "supervisor"
	ReasonChild      = "child"
	ReasonIdentity   = "identity"
	ReasonAlready    = "already"
	ReasonEffort     = "effort"
)

type Input struct {
	Kind          string
	Model         *string
	Supervisor    bool
	Child         bool
	Identity      *string
	Effort        *string
	RuntimeEffort *string
	DefaultEffort string
}

type Decision struct {
	Applies bool
	Reason  string
	Model   string
	Effort  *string
}

type Counts struct {
	Switched int `json:"switched"`
	Waiting  int `json:"waiting"`
	Excluded int `json:"excluded"`
}

type Applier interface {
	Counts(ctx context.Context) (Counts, error)
	Changed()
}

func IdentityName(identity *string) string {
	if identity == nil || *identity == "" {
		return DefaultIdentity
	}
	return *identity
}

func Decide(cfg config.TurboCfg, in Input) Decision {
	switch {
	case !cfg.Enabled:
		return Decision{Reason: ReasonOff}
	case in.Kind != Kind:
		return Decision{Reason: ReasonKind}
	case in.Supervisor:
		return Decision{Reason: ReasonSupervisor}
	case in.Child:
		return Decision{Reason: ReasonChild}
	case slices.Contains(cfg.SkipIdentities, IdentityName(in.Identity)):
		return Decision{Reason: ReasonIdentity}
	case alreadyOn(in.Model):
		return Decision{Reason: ReasonAlready}
	}
	return Decision{Applies: true, Model: Model, Effort: effort(in)}
}

func alreadyOn(model *string) bool {
	if model == nil {
		return false
	}
	alias, ok := runaux.ClaudeAliasOf(*model)
	return ok && alias == Model
}

func effort(in Input) *string {
	for _, e := range []*string{in.Effort, in.RuntimeEffort, &in.DefaultEffort} {
		if e != nil && *e != "" {
			out := *e
			return &out
		}
	}
	return nil
}
