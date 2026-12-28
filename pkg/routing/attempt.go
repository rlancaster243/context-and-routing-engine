package routing

import (
	"context"
	"errors"
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

var failureReasonOrder = []error{
	ErrInvalidInput,
	ErrOverflow,
	ErrProviderPanic,
	ErrLedger,
	ErrBudgetExceeded,
	ErrCanceled,
	ErrEscalatedUnresolved,
	ErrProvider,
}

func (e *Engine) dispatch(ctx context.Context, st *execState, res *reservation, changed bool) (resp Response, dispatched bool, providerErr error, terminalErr error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if _, recErr := e.reconcile(st, res, Response{}); recErr != nil {
			return Response{}, false, nil, errors.Join(recErr, ErrCanceled, ctxErr)
		}
		return Response{}, false, nil, errors.Join(ErrCanceled, ctxErr)
	}

	res.dispatched = true
	st.dispatched++
	tier := e.tiers[res.tier].Tier
	if changed {
		st.chain = append(st.chain, tier)
	}
	st.selected = tier

	var panicErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				_, recErr := e.reconcile(st, res, Response{UsageMissing: true})
				err := fmt.Errorf("routing: provider panic (%v): %w", r, ErrProviderPanic)
				if recErr != nil {
					err = errors.Join(err, recErr)
				}
				panicErr = err
			}
		}()
		resp, providerErr = e.provider.Complete(withAttempt(ctx, st.dispatched), tier, st.req)
	}()
	if panicErr != nil {
		return Response{}, true, nil, panicErr
	}
	// A failed provider call that reports no usage is charged the full reservation.
	if providerErr != nil && !resp.UsageMissing && resp.Usage == (telemetry.TokenUsage{}) {
		resp.UsageMissing = true
	}

	exceeded, recErr := e.reconcile(st, res, resp)
	if recErr != nil {
		return Response{}, true, nil, recErr
	}
	if exceeded {
		return Response{}, true, nil, ErrBudgetExceeded
	}
	return resp, true, providerErr, nil
}

func retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var httpErr HTTPError
	if errors.As(err, &httpErr) {
		return isRetryableHTTPStatus(httpErr.StatusCode)
	}
	var httpErrPtr *HTTPError
	if errors.As(err, &httpErrPtr) && httpErrPtr != nil {
		return isRetryableHTTPStatus(httpErrPtr.StatusCode)
	}
	return false
}

func failureReason(err error) string {
	if err == nil {
		return ""
	}
	for _, sentinel := range failureReasonOrder {
		if errors.Is(err, sentinel) {
			return sentinel.Error()
		}
	}
	return ErrProvider.Error()
}
