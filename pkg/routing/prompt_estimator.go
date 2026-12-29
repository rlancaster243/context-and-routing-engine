package routing

import (
	"math"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// PromptEstimator estimates the input tokens to reserve for a provider attempt.
// It must return a non-negative estimate or an error and may be called concurrently.
type PromptEstimator func(req Request) (int64, error)

// PromptEstimator returns the configured estimator for tier, or
// DefaultOpenAIPromptEstimator when there is no override. A caller wrapping p
// can pass the returned estimator through Config.PromptEstimators.
func (p *OpenAIProvider) PromptEstimator(tier telemetry.Tier) PromptEstimator {
	if estimator := p.promptEstimators[tier]; estimator != nil {
		return estimator
	}
	return DefaultOpenAIPromptEstimator
}

// DefaultOpenAIPromptEstimator estimates input tokens for an OpenAI-compatible
// chat request as 75 + 4 per chat message + ceil(3 * PromptTokens(req) / 2).
// A nonempty system prefix counts as one chat message.
func DefaultOpenAIPromptEstimator(req Request) (int64, error) {
	prompt, err := PromptTokens(req)
	if err != nil {
		return 0, err
	}

	overhead := int64(75)
	if req.SystemPrefix != "" {
		overhead += 4
	}
	messages := int64(len(req.Messages))
	if messages > (math.MaxInt64-overhead)/4 {
		return 0, ErrOverflow
	}
	overhead += 4 * messages

	// ceil(prompt * 3 / 2) = prompt + ceil(prompt / 2).
	margin, err := add(prompt, prompt/2+prompt%2)
	if err != nil {
		return 0, err
	}
	return add(overhead, margin)
}
