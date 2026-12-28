// Package telemetry provides shared routing records and deterministic accounting helpers.
package telemetry

import (
	"errors"
	"math"
	"math/big"
	"slices"
)

// Tier identifies a configured model tier.
type Tier string

const (
	// TierFast identifies the fast tier.
	TierFast Tier = "fast"
	// TierBalanced identifies the balanced tier.
	TierBalanced Tier = "balanced"
	// TierFrontier identifies the frontier tier.
	TierFrontier Tier = "frontier"
)

// TokenUsage counts input and output tokens. Cached tokens are part of input.
type TokenUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

// RoutingRecord records a routing decision and its outcome as flat JSON.
type RoutingRecord struct {
	RequestID     string `json:"request_id"`
	SelectedTier  Tier   `json:"selected_tier"`
	FallbackChain []Tier `json:"fallback_chain"`
	InputTokens   int64  `json:"input_tokens"`
	CachedTokens  int64  `json:"cached_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
	CostMicroUSD  int64  `json:"cost_micro_usd"`
	LatencyMs     int64  `json:"latency_ms"`
	Succeeded     bool   `json:"succeeded"`
	FailureReason string `json:"failure_reason"`
}

// MicroUSDPerUSD is the number of microdollars in one US dollar.
const MicroUSDPerUSD int64 = 1_000_000

var (
	// ErrInvalidInput indicates an invalid telemetry value.
	ErrInvalidInput = errors.New("telemetry: invalid input")
	// ErrOverflow indicates a result that exceeds int64.
	ErrOverflow = errors.New("telemetry: overflow")
)

// TierPrice specifies microdollars per million tokens for each usage category.
type TierPrice struct {
	InputMicroUSDPerMillion       int64 `json:"input_micro_usd_per_million"`
	CachedInputMicroUSDPerMillion int64 `json:"cached_input_micro_usd_per_million"`
	OutputMicroUSDPerMillion      int64 `json:"output_micro_usd_per_million"`
}

// AddMicroUSD adds two nonnegative microdollar amounts.
func AddMicroUSD(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, ErrInvalidInput
	}
	return addNonnegative(a, b)
}

func addNonnegative(a, b int64) (int64, error) {
	if a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

func validUsage(input, cached, output int64) bool {
	return input >= 0 && cached >= 0 && output >= 0 && cached <= input
}

// TotalTokens adds input and output tokens, counting cached input once.
func TotalTokens(u TokenUsage) (int64, error) {
	if !validUsage(u.InputTokens, u.CachedTokens, u.OutputTokens) {
		return 0, ErrInvalidInput
	}
	return addNonnegative(u.InputTokens, u.OutputTokens)
}

// CalculateCostMicroUSD prices usage and rounds the combined cost up once.
func CalculateCostMicroUSD(u TokenUsage, p TierPrice) (int64, error) {
	if !validUsage(u.InputTokens, u.CachedTokens, u.OutputTokens) ||
		p.InputMicroUSDPerMillion < 0 || p.CachedInputMicroUSDPerMillion < 0 ||
		p.OutputMicroUSDPerMillion < 0 {
		return 0, ErrInvalidInput
	}

	var numerator, term big.Int
	numerator.Mul(big.NewInt(u.InputTokens-u.CachedTokens), big.NewInt(p.InputMicroUSDPerMillion))
	numerator.Add(&numerator, term.Mul(big.NewInt(u.CachedTokens), big.NewInt(p.CachedInputMicroUSDPerMillion)))
	numerator.Add(&numerator, term.Mul(big.NewInt(u.OutputTokens), big.NewInt(p.OutputMicroUSDPerMillion)))
	numerator.Add(&numerator, big.NewInt(999_999))
	numerator.Quo(&numerator, big.NewInt(1_000_000))
	if !numerator.IsInt64() {
		return 0, ErrOverflow
	}
	return numerator.Int64(), nil
}

// EstimateTokens returns the UTF-8 byte length divided by four, rounded up.
func EstimateTokens(text string) int64 {
	return (int64(len(text)) + 3) / 4
}

// NearestRank returns the p50 or p95 nearest-rank value without modifying values.
func NearestRank(values []int64, p int) (int64, bool) {
	if len(values) == 0 || (p != 50 && p != 95) {
		return 0, false
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	n := len(sorted)
	rank := p*(n/100) + (p*(n%100)+99)/100
	return sorted[rank-1], true
}
