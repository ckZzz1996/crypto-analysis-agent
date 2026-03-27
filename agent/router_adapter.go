package agent

import (
	"context"

	"crypto-analysis-agent/routing"
	"crypto-analysis-agent/workflow"
)

// routerAdapter wraps *routing.Router so it satisfies workflow.IntentRouter.
// This avoids a cross-package import cycle (routing does not import workflow).
type routerAdapter struct {
	r *routing.Router
}

// NewRouterAdapter wraps a *routing.Router as a workflow.IntentRouter.
func NewRouterAdapter(r *routing.Router) workflow.IntentRouter {
	return &routerAdapter{r: r}
}

// RouteQuestion implements workflow.IntentRouter.
func (a *routerAdapter) RouteQuestion(ctx context.Context, question string) workflow.RouteOutput {
	result := a.r.Route(ctx, question)
	return workflow.RouteOutput{
		Intent:        result.GetIntent(),
		PrimarySymbol: result.GetPrimarySymbol(),
		PlanHintText:  result.PlanHint(),
	}
}

