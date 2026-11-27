package syncing

import (
	"context"
	"time"
)

type phaseObserverKey struct{}

// PhaseSemanticValidation names the single semantic validation pass. It runs
// inside the Store import entry point, so an HTTP handler and a direct Store
// caller both execute exactly one pass, and the HTTP boundary reports that same
// duration through ObservePhases instead of repeating the work.
const PhaseSemanticValidation = "semantic_validation"

// SemanticValidationBudget bounds that one pass. Exceeding it fails the upload
// instead of committing a bundle that was only partly examined.
const SemanticValidationBudget = 5 * time.Second

type phaseBudgetKey struct{}

// PhaseBudget reports a budget declared with WithPhaseBudget.
func PhaseBudget(ctx context.Context, name string) (time.Duration, bool) {
	budgets, _ := ctx.Value(phaseBudgetKey{}).(map[string]time.Duration)
	budget, ok := budgets[name]
	return budget, ok
}

func PhaseTimer(ctx context.Context, name string) func() {
	start := time.Now()
	return func() {
		if observer, ok := ctx.Value(phaseObserverKey{}).(func(string, time.Duration)); ok {
			observer(name, time.Since(start))
		}
	}
}
