package routing

import (
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// BudgetSnapshot captures point-in-time settled and reserved budget counters.
type BudgetSnapshot struct {
	SettledCostMicroUSD     int64
	SettledTokens           int64
	ReservedCostMicroUSD    int64
	ReservedTokens          int64
	OutstandingReservations int64
	SettledInputTokens      int64
	SettledCachedTokens     int64
	SettledOutputTokens     int64
}

type requestUsage struct {
	usage   telemetry.TokenUsage
	cost    int64
	latency int64
}

type reservation struct {
	tier       int
	input      int64
	output     int64
	tokens     int64
	cost       int64
	dispatched bool
	done       bool
}

func fits(used, amount, cap int64) bool {
	return used >= 0 && amount >= 0 && used <= cap && amount <= cap-used
}

func fitsSum(a, b, amount, cap int64) bool {
	return fits(a, b, cap) && fits(a+b, amount, cap)
}

func (e *Engine) reserve(st *execState, tier int) (*reservation, error) {
	if tier < 0 || tier >= len(e.tiers) || st.prompt < 0 || st.req.MaxOutputTokens < 0 {
		return nil, ErrInvalidInput
	}
	tc := e.tiers[tier]

	input := st.prompt
	estimator := e.promptEstimators[tc.Tier]
	if provider, ok := e.provider.(PromptEstimatorProvider); estimator == nil && ok && !isTypedNil(provider) {
		estimator = provider.PromptEstimator(tc.Tier)
	}
	if estimator != nil {
		estimate, err := estimator(st.req)
		if err != nil {
			return nil, fmt.Errorf("routing: prompt estimate for tier %q: %w", tc.Tier, classifyPromptEstimatorError(err))
		}
		input = estimate
	}

	tokens, err := add(input, st.req.MaxOutputTokens)
	if err != nil {
		return nil, err
	}
	cost, err := telemetry.CalculateCostMicroUSD(telemetry.TokenUsage{
		InputTokens:  input,
		OutputTokens: st.req.MaxOutputTokens,
	}, tc.Price())
	if err != nil {
		return nil, mapTelemetryErr(err)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.failed {
		return nil, ErrOverflow
	}

	reqCostCap := min(st.req.MaxCostMicroUSD, e.policy.PerRequestMaxMicroUSD)
	if !fits(st.used.cost, cost, reqCostCap) ||
		!fitsSum(st.used.usage.InputTokens, st.used.usage.OutputTokens, tokens, e.policy.PerRequestMaxTokens) ||
		!fitsSum(e.budget.SettledCostMicroUSD, e.budget.ReservedCostMicroUSD, cost, e.policy.PerRunMaxMicroUSD) ||
		!fitsSum(e.budget.SettledTokens, e.budget.ReservedTokens, tokens, e.policy.PerRunMaxTokens) {
		return nil, ErrBudgetExceeded
	}

	e.budget.ReservedCostMicroUSD += cost
	e.budget.ReservedTokens += tokens
	e.budget.OutstandingReservations++

	return &reservation{
		tier:   tier,
		input:  input,
		output: st.req.MaxOutputTokens,
		tokens: tokens,
		cost:   cost,
	}, nil
}
