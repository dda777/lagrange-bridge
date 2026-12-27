package produce

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/site"
)

var errHalted = errors.New("production does not run on the site")

// Planner asks the site for plans. How often is up to the engine.
type Planner struct {
	Gate *Gate
	// Ask posts the game's replies to the site and gives the plan.
	Ask func(ctx context.Context, cargo, industry json.RawMessage) (json.RawMessage, error)
}

func (p *Planner) Plan(ctx context.Context, cargo, industry json.RawMessage) (engine.Plan, error) {
	if p.Gate.verdict().why != "" {
		return engine.Plan{}, errHalted
	}
	raw, err := p.Ask(ctx, cargo, industry)
	switch {
	case site.StatusOf(err) == http.StatusNotFound && site.CodeOf(err) == "no_draft":
		p.Gate.goalIs("")
		return engine.Plan{Incomplete: true}, nil
	case site.StatusOf(err) == http.StatusConflict:
		p.Gate.halt()
		return engine.Plan{}, errHalted
	case err != nil:
		return engine.Plan{}, err
	}
	plan, err := engine.ParsePlan(raw)
	if err == nil && plan.Goal != "" {
		p.Gate.goalIs(plan.Goal)
	}
	return plan, err
}
