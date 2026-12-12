//go:build unix

package promote

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
)

type CclassPromoter struct {
	S *Service
}

func (p CclassPromoter) Promote(ctx context.Context, botID string, req cclass.PromoteRequest) (map[string]any, error) {
	return p.S.Promote(ctx, botID, Request{Name: req.Name, Model: req.Model, Effort: req.Effort})
}

var _ cclass.Promoter = CclassPromoter{}
