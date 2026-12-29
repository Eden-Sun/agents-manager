package pickapi

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

const maxProposeRunes = 500

type proposeBody struct {
	Text string `json:"text"`
}

type proposeResult struct {
	Order          []string `json:"order"`
	OrderEffective []string `json:"order_effective"`
	NotUnderstood  []string `json:"not_understood"`
	Error          string   `json:"error"`
}

func propose(d *Deps, w http.ResponseWriter, r *http.Request) (any, error) {
	var body proposeBody
	if err := readBody(w, r, &body); err != nil {
		return nil, err
	}
	text := strings.TrimSpace(body.Text)
	if n := utf8.RuneCountInString(text); n < 1 || n > maxProposeRunes {
		return nil, invalid("text must be 1 to 500 characters")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), compileTimeout)
	defer cancel()
	proposal, problem := pickrules.CompileOrder(ctx, d.API, text)
	result := proposeResult{Order: []string{}, OrderEffective: []string{}, NotUnderstood: proposal.NotUnderstood, Error: problem}
	if result.NotUnderstood == nil {
		result.NotUnderstood = []string{}
	}
	if problem == "" {
		result.Order = proposal.Order
		result.OrderEffective = pickrules.EffectiveOrder(proposal.Order)
	}
	return result, nil
}
