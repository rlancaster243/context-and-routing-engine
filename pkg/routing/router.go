package routing

import (
	"context"
	"errors"
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// Execute routes req through configured tiers under budget and validation policy,
// recording exactly one telemetry.RoutingRecord in the engine ledger.
func (e *Engine) Execute(ctx context.Context, req Request, validate Validator) (Response, telemetry.RoutingRecord, error) {
	st := &execState{
		req:   req,
		chain: []telemetry.Tier{},
	}
	resp, err := e.execute(ctx, st, validate)

	rec := telemetry.RoutingRecord{
		RequestID:     req.ID,
		SelectedTier:  st.selected,
		FallbackChain: st.chain,
		InputTokens:   st.used.usage.InputTokens,
		CachedTokens:  st.used.usage.CachedTokens,
		OutputTokens:  st.used.usage.OutputTokens,
		CostMicroUSD:  st.used.cost,
		LatencyMs:     st.used.latency,
		Succeeded:     err == nil,
		FailureReason: failureReason(err),
	}

	if lerr := e.ledger.RecordRouting(rec); lerr != nil {
		if err != nil {
			err = errors.Join(err, ErrLedger, lerr)
		} else {
			err = errors.Join(ErrLedger, lerr)
		}
		rec.Succeeded = false
		rec.FailureReason = failureReason(err)
		return Response{Tier: st.selected}, rec, err
	}

	if err != nil {
		return Response{Tier: st.selected}, rec, err
	}

	resp.Tier = st.selected
	return resp, rec, nil
}

func (e *Engine) execute(ctx context.Context, st *execState, validate Validator) (Response, error) {
	if ctx == nil {
		return Response{}, fmt.Errorf("routing: nil context: %w", ErrInvalidInput)
	}
	if st.req.ID == "" {
		return Response{}, fmt.Errorf("routing: empty request id: %w", ErrInvalidInput)
	}
	if st.req.MaxCostMicroUSD < 0 {
		return Response{}, fmt.Errorf("routing: negative max cost: %w", ErrInvalidInput)
	}
	if st.req.MaxOutputTokens < 0 {
		return Response{}, fmt.Errorf("routing: negative max output tokens: %w", ErrInvalidInput)
	}

	initial, err := InitialTier(st.req.Difficulty, st.req.Risk)
	if err != nil {
		return Response{}, err
	}
	prompt, err := PromptTokens(st.req)
	if err != nil {
		return Response{}, err
	}
	st.prompt = prompt

	current := e.index[initial]
	if e.alwaysFrontier {
		current = e.index[telemetry.TierFrontier]
	}
	target := current
	retries := 0
	downgraded := false

	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Response{}, errors.Join(ErrCanceled, ctxErr)
		}

		res, err := e.reserve(st, target)
		// Only a reservation cap denial permits downgrade. Estimator errors are wrapped.
		if err == ErrBudgetExceeded && e.policy.DowngradeOnCap && !e.alwaysFrontier {
			for lower := target - 1; lower >= 0; lower-- {
				r, rerr := e.reserve(st, lower)
				if rerr == nil {
					res = r
					err = nil
					target = lower
					retries = 0
					downgraded = true
					break
				}
				if rerr != ErrBudgetExceeded {
					err = rerr
					break
				}
			}
		}
		if err != nil {
			return Response{}, err
		}

		changed := target != current
		resp, _, perr, terr := e.dispatch(ctx, st, res, changed)
		if terr != nil {
			return Response{}, terr
		}
		current = target

		var cause error
		if perr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Response{}, errors.Join(ErrCanceled, ctxErr)
			}
			if errors.Is(perr, ErrInvalidInput) || errors.Is(perr, ErrOverflow) {
				return Response{}, perr
			}
			if retryable(perr) {
				if retries < e.policy.MaxRetries {
					retries++
					target = current
					continue
				}
				cause = perr
			} else {
				return Response{}, fmt.Errorf("%w: %w", ErrProvider, perr)
			}
		} else {
			if validate == nil {
				return resp, nil
			}
			verr := validate(resp)
			if verr == nil {
				return resp, nil
			}
			cause = fmt.Errorf("%w: %w", ErrValidation, verr)
		}

		if e.alwaysFrontier || downgraded || current+1 >= len(e.tiers) {
			return Response{}, fmt.Errorf("%w: %w", ErrEscalatedUnresolved, cause)
		}
		target = current + 1
		retries = 0
	}
}
