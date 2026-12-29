package routing

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// Sentinel errors whose names are used as RoutingRecord failure_reason values.
var (
	// ErrBudgetExceeded indicates a request or run exceeded configured budget caps.
	ErrBudgetExceeded = errors.New("ErrBudgetExceeded")
	// ErrEscalatedUnresolved indicates all candidate tiers failed to satisfy the request.
	ErrEscalatedUnresolved = errors.New("ErrEscalatedUnresolved")
	// ErrInvalidInput indicates invalid routing configuration, request, or response data.
	ErrInvalidInput = errors.New("ErrInvalidInput")
	// ErrOverflow indicates an integer arithmetic overflow during accounting.
	ErrOverflow = errors.New("ErrOverflow")
	// ErrTimeout indicates a provider attempt timed out.
	ErrTimeout = errors.New("ErrTimeout")
	// ErrProvider indicates a provider call failed.
	ErrProvider = errors.New("ErrProvider")
	// ErrValidation indicates a provider response failed caller validation.
	ErrValidation = errors.New("ErrValidation")
	// ErrCanceled indicates the caller context was canceled.
	ErrCanceled = errors.New("ErrCanceled")
	// ErrLedger indicates a failure recording telemetry to the ledger.
	ErrLedger = errors.New("ErrLedger")
	// ErrProviderPanic indicates a provider panicked during completion.
	ErrProviderPanic = errors.New("ErrProviderPanic")
)

// HTTPError represents a non-2xx HTTP response returned by a provider.
type HTTPError struct {
	StatusCode int
}

// Error returns a formatted provider HTTP status error message.
func (e HTTPError) Error() string {
	return fmt.Sprintf("routing: provider HTTP status %d", e.StatusCode)
}

// Unwrap allows HTTPError to match ErrProvider with errors.Is.
func (e HTTPError) Unwrap() error {
	return ErrProvider
}

func isRetryableHTTPStatus(code int) bool {
	return code == 429 || (code >= 500 && code <= 599)
}

func isNonRetryableProviderErr(err error) bool {
	var httpErr HTTPError
	if errors.As(err, &httpErr) {
		return !isRetryableHTTPStatus(httpErr.StatusCode)
	}
	var httpErrPtr *HTTPError
	if errors.As(err, &httpErrPtr) && httpErrPtr != nil {
		return !isRetryableHTTPStatus(httpErrPtr.StatusCode)
	}
	return errors.Is(err, ErrProvider)
}

// ExitCode maps a routing error to a process exit code.
// Exit code 0 indicates success, 1 indicates operational/budget/escalation/cancel failure,
// and 2 indicates configuration, accounting, ledger, panic, nonretryable provider, or unknown failure.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, ErrInvalidInput) ||
		errors.Is(err, ErrOverflow) ||
		errors.Is(err, ErrLedger) ||
		errors.Is(err, ErrProviderPanic) ||
		errors.Is(err, telemetry.ErrInvalidInput) ||
		errors.Is(err, telemetry.ErrOverflow) {
		return 2
	}
	if errors.Is(err, ErrEscalatedUnresolved) {
		return 1
	}
	if isNonRetryableProviderErr(err) {
		return 2
	}
	if errors.Is(err, ErrBudgetExceeded) ||
		errors.Is(err, ErrCanceled) ||
		errors.Is(err, context.Canceled) {
		return 1
	}
	return 2
}

func add(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("routing: negative operand (%d, %d): %w", a, b, ErrInvalidInput)
	}
	if a > math.MaxInt64-b {
		return 0, fmt.Errorf("routing: int64 overflow (%d + %d): %w", a, b, ErrOverflow)
	}
	return a + b, nil
}

func mapTelemetryErr(err error) error {
	if err == nil {
		return nil
	}
	var mapped []error
	if errors.Is(err, telemetry.ErrInvalidInput) {
		mapped = append(mapped, ErrInvalidInput)
	}
	if errors.Is(err, telemetry.ErrOverflow) {
		mapped = append(mapped, ErrOverflow)
	}
	if len(mapped) == 0 {
		return err
	}
	mapped = append(mapped, err)
	return errors.Join(mapped...)
}

type attemptKey struct{}

func withAttempt(ctx context.Context, n int64) context.Context {
	return context.WithValue(ctx, attemptKey{}, n)
}

// AttemptFromContext returns the 1-based attempt number across all dispatched
// tries of one request, if present in ctx.
func AttemptFromContext(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	n, ok := ctx.Value(attemptKey{}).(int64)
	return n, ok
}

func classifyPromptEstimatorError(err error) error {
	for _, sentinel := range failureReasonOrder {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrTimeout) || errors.Is(err, ErrValidation) ||
		errors.Is(err, telemetry.ErrInvalidInput) || errors.Is(err, telemetry.ErrOverflow) {
		return err
	}
	return errors.Join(ErrInvalidInput, err)
}
