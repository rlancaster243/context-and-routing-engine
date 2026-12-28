// Package routing implements budget-aware, tier-escalating model request routing.
package routing

import (
	"context"
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// Difficulty classifies task complexity for initial tier selection.
type Difficulty string

const (
	// DifficultyLow represents a simple task.
	DifficultyLow Difficulty = "low"
	// DifficultyMedium represents a moderate task.
	DifficultyMedium Difficulty = "medium"
	// DifficultyHigh represents a complex task.
	DifficultyHigh Difficulty = "high"
)

// RiskClass classifies task risk for initial tier selection.
type RiskClass string

const (
	// RiskLow represents a low-risk task.
	RiskLow RiskClass = "low"
	// RiskMedium represents a medium-risk task.
	RiskMedium RiskClass = "medium"
	// RiskHigh represents a high-risk task.
	RiskHigh RiskClass = "high"
)

// Message represents a single chat turn sent to a provider.
type Message struct {
	Role    string
	Content string
}

// Request describes a routable model completion request.
type Request struct {
	ID              string
	SystemPrefix    string
	Messages        []Message
	Difficulty      Difficulty
	Risk            RiskClass
	MaxCostMicroUSD int64
	MaxOutputTokens int64
}

// Response captures a provider completion result and its accounting metadata.
type Response struct {
	Content   string
	Tier      telemetry.Tier
	Usage     telemetry.TokenUsage
	LatencyMs int64 `json:"latency_ms"`
	// UsageMissing is true when the provider did not report usage; a failed
	// call returning zero usage is also treated as missing usage.
	UsageMissing bool `json:"-"`
}

// Validator checks whether a provider response satisfies caller requirements.
type Validator func(resp Response) error

// Provider executes completion requests against a specific model tier.
type Provider interface {
	Complete(ctx context.Context, tier telemetry.Tier, req Request) (Response, error)
}

// BudgetPolicy configures per-request and per-run cost, token, and retry limits.
type BudgetPolicy struct {
	PerRequestMaxMicroUSD int64
	PerRunMaxMicroUSD     int64
	PerRequestMaxTokens   int64
	PerRunMaxTokens       int64
	MaxRetries            int
	DowngradeOnCap        bool
}

// Router executes requests across configured tiers and records routing outcomes.
type Router interface {
	Execute(ctx context.Context, req Request, validate Validator) (Response, telemetry.RoutingRecord, error)
}

// TierConfig defines pricing and simulated latency parameters for a model tier.
type TierConfig struct {
	Tier                          telemetry.Tier `json:"tier"`
	InputMicroUSDPerMillion       int64          `json:"input_micro_usd_per_million"`
	CachedInputMicroUSDPerMillion int64          `json:"cached_input_micro_usd_per_million"`
	OutputMicroUSDPerMillion      int64          `json:"output_micro_usd_per_million"`
	BaseLatencyMs                 int64          `json:"base_latency_ms"`
	JitterMs                      int64          `json:"jitter_ms"`
}

// Price returns the telemetry pricing configuration for the tier.
func (t TierConfig) Price() telemetry.TierPrice {
	return telemetry.TierPrice{
		InputMicroUSDPerMillion:       t.InputMicroUSDPerMillion,
		CachedInputMicroUSDPerMillion: t.CachedInputMicroUSDPerMillion,
		OutputMicroUSDPerMillion:      t.OutputMicroUSDPerMillion,
	}
}

// ValidateTiers verifies that tiers are uniquely named, nonnegatively configured,
// and contain fast, balanced, and frontier in ascending capability order.
func ValidateTiers(tiers []TierConfig) error {
	seen := make(map[telemetry.Tier]struct{}, len(tiers))
	fastIdx, balancedIdx, frontierIdx := -1, -1, -1

	for i, tc := range tiers {
		if tc.Tier == "" {
			return fmt.Errorf("routing: tier at index %d has empty name: %w", i, ErrInvalidInput)
		}
		if _, dup := seen[tc.Tier]; dup {
			return fmt.Errorf("routing: duplicate tier %q: %w", tc.Tier, ErrInvalidInput)
		}
		seen[tc.Tier] = struct{}{}

		if tc.InputMicroUSDPerMillion < 0 ||
			tc.CachedInputMicroUSDPerMillion < 0 ||
			tc.OutputMicroUSDPerMillion < 0 ||
			tc.BaseLatencyMs < 0 ||
			tc.JitterMs < 0 {
			return fmt.Errorf("routing: tier %q has negative config value: %w", tc.Tier, ErrInvalidInput)
		}

		switch tc.Tier {
		case telemetry.TierFast:
			fastIdx = i
		case telemetry.TierBalanced:
			balancedIdx = i
		case telemetry.TierFrontier:
			frontierIdx = i
		}
	}

	if fastIdx < 0 || balancedIdx < 0 || frontierIdx < 0 ||
		!(fastIdx < balancedIdx && balancedIdx < frontierIdx) {
		return fmt.Errorf("routing: tiers must contain fast, balanced, frontier in order: %w", ErrInvalidInput)
	}
	return nil
}

// InitialTier selects the starting tier from request difficulty and risk class.
func InitialTier(d Difficulty, r RiskClass) (telemetry.Tier, error) {
	switch d {
	case DifficultyLow, DifficultyMedium, DifficultyHigh:
	default:
		return "", fmt.Errorf("routing: unknown difficulty %q: %w", d, ErrInvalidInput)
	}
	switch r {
	case RiskLow, RiskMedium, RiskHigh:
	default:
		return "", fmt.Errorf("routing: unknown risk class %q: %w", r, ErrInvalidInput)
	}

	if d == DifficultyHigh || r == RiskHigh {
		return telemetry.TierFrontier, nil
	}
	if d == DifficultyMedium || r == RiskMedium {
		return telemetry.TierBalanced, nil
	}
	return telemetry.TierFast, nil
}

// PromptTokens estimates total input tokens for a request's system prefix and messages.
func PromptTokens(req Request) (int64, error) {
	total := telemetry.EstimateTokens(req.SystemPrefix)
	var err error
	for _, msg := range req.Messages {
		total, err = add(total, telemetry.EstimateTokens(msg.Content))
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}
