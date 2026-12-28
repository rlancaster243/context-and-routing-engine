package routing

import (
	"errors"
	"math"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func (e *Engine) accumulate(dst *int64, v int64, errs *[]error) {
	if *dst > math.MaxInt64-v {
		*dst = math.MaxInt64
		e.failed = true
		*errs = append(*errs, ErrOverflow)
		return
	}
	*dst += v
}

func (e *Engine) reconcile(st *execState, res *reservation, resp Response) (exceeded bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if res == nil || res.done {
		return false, nil
	}
	res.done = true

	e.budget.ReservedCostMicroUSD -= res.cost
	e.budget.ReservedTokens -= res.tokens
	e.budget.OutstandingReservations--

	if !res.dispatched {
		return false, nil
	}

	usage := telemetry.TokenUsage{
		InputTokens:  res.input,
		OutputTokens: res.output,
	}
	cost := res.cost
	var errs []error

	if !resp.UsageMissing {
		if _, terr := telemetry.TotalTokens(resp.Usage); terr != nil {
			errs = append(errs, mapTelemetryErr(terr))
		} else if c, cerr := telemetry.CalculateCostMicroUSD(resp.Usage, e.tiers[res.tier].Price()); cerr != nil {
			errs = append(errs, mapTelemetryErr(cerr))
		} else {
			usage = resp.Usage
			cost = c
			exceeded = cost > res.cost ||
				usage.InputTokens+usage.OutputTokens > res.tokens ||
				usage.OutputTokens > res.output
		}
	}

	e.accumulate(&st.used.usage.InputTokens, usage.InputTokens, &errs)
	e.accumulate(&st.used.usage.CachedTokens, usage.CachedTokens, &errs)
	e.accumulate(&st.used.usage.OutputTokens, usage.OutputTokens, &errs)
	e.accumulate(&st.used.cost, cost, &errs)

	e.accumulate(&e.budget.SettledInputTokens, usage.InputTokens, &errs)
	e.accumulate(&e.budget.SettledCachedTokens, usage.CachedTokens, &errs)
	e.accumulate(&e.budget.SettledOutputTokens, usage.OutputTokens, &errs)
	e.accumulate(&e.budget.SettledCostMicroUSD, cost, &errs)
	e.accumulate(&e.budget.SettledTokens, usage.InputTokens, &errs)
	e.accumulate(&e.budget.SettledTokens, usage.OutputTokens, &errs)

	if resp.LatencyMs < 0 {
		errs = append(errs, ErrInvalidInput)
	} else {
		e.accumulate(&st.used.latency, resp.LatencyMs, &errs)
	}

	return exceeded, errors.Join(errs...)
}
