package routing

import (
	"math"
	"math/big"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// PromptEstimator estimates the input tokens to reserve for a provider attempt.
// It must return a non-negative estimate or an error and may be called concurrently.
type PromptEstimator func(req Request) (int64, error)

// PromptEstimatorProvider optionally supplies a reservation estimator per tier.
type PromptEstimatorProvider interface {
	PromptEstimator(tier telemetry.Tier) PromptEstimator
}

// PromptEstimator returns the configured estimator for tier, or
// DefaultOpenAIPromptEstimator when there is no override. A caller wrapping p
// can pass the returned estimator through Config.PromptEstimators. A nil
// receiver returns nil.
func (p *OpenAIProvider) PromptEstimator(tier telemetry.Tier) PromptEstimator {
	if p == nil {
		return nil
	}
	if estimator := p.promptEstimators[tier]; estimator != nil {
		return estimator
	}
	return DefaultOpenAIPromptEstimator
}

const (
	defaultFixedOverhead      = 100
	defaultPerMessageOverhead = 24
)

var defaultOpenAIPromptEstimator, _ = NewPromptEstimator(defaultFixedOverhead, defaultPerMessageOverhead, 2, 1)

// DefaultOpenAIPromptEstimator estimates input as 100 + 24*N + 2*PromptTokens(req).
// N counts messages, including one for a nonempty system prefix.
func DefaultOpenAIPromptEstimator(req Request) (int64, error) {
	return defaultOpenAIPromptEstimator(req)
}

// NewPromptEstimator constructs a reservation estimator with fixed and per-message
// overhead plus ceil(PromptTokens(req) * contentNumerator / contentDenominator).
// A nonempty system prefix counts as one message. Overheads and numerator must
// be non-negative and the denominator must be positive.
func NewPromptEstimator(fixedOverhead, perMessageOverhead, contentNumerator, contentDenominator int64) (PromptEstimator, error) {
	if fixedOverhead < 0 || perMessageOverhead < 0 || contentNumerator < 0 || contentDenominator <= 0 {
		return nil, ErrInvalidInput
	}
	return func(req Request) (int64, error) {
		overhead, err := promptOverhead(req, fixedOverhead, perMessageOverhead)
		if err != nil {
			return 0, err
		}
		prompt, err := PromptTokens(req)
		if err != nil {
			return 0, err
		}
		denominator := big.NewInt(contentDenominator)
		content := new(big.Int).Mul(big.NewInt(prompt), big.NewInt(contentNumerator))
		content.Add(content, big.NewInt(contentDenominator-1))
		content.Quo(content, denominator)
		if !content.IsInt64() {
			return 0, ErrOverflow
		}
		return add(overhead, content.Int64())
	}, nil
}

// StrictOpenAIPromptEstimator estimates input as 100 + 24*N plus the byte
// length of the system prefix and all message content.
func StrictOpenAIPromptEstimator(req Request) (int64, error) {
	total, err := promptOverhead(req, defaultFixedOverhead, defaultPerMessageOverhead)
	if err != nil {
		return 0, err
	}
	total, err = add(total, int64(len(req.SystemPrefix)))
	for _, msg := range req.Messages {
		if err != nil {
			return 0, err
		}
		total, err = add(total, int64(len(msg.Content)))
	}
	return total, err
}

func promptOverhead(req Request, fixed, perMessage int64) (int64, error) {
	if req.SystemPrefix != "" {
		var err error
		fixed, err = add(fixed, perMessage)
		if err != nil {
			return 0, err
		}
	}
	messages := int64(len(req.Messages))
	if perMessage > 0 && messages > (math.MaxInt64-fixed)/perMessage {
		return 0, ErrOverflow
	}
	return fixed + perMessage*messages, nil
}
