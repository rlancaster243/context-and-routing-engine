package routing

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// Config configures a routing Engine.
type Config struct {
	Tiers          []TierConfig
	Policy         BudgetPolicy
	Provider       Provider
	Ledger         telemetry.Ledger
	AlwaysFrontier bool
	// PromptEstimators overrides input token estimates for reservations by tier.
	// Entries take precedence over a provider's reservation estimates.
	PromptEstimators map[telemetry.Tier]PromptEstimator
}

// Engine executes budget-governed, tier-escalating requests with isolated accounting.
type Engine struct {
	mu               sync.Mutex
	tiers            []TierConfig
	index            map[telemetry.Tier]int
	policy           BudgetPolicy
	provider         Provider
	ledger           telemetry.Ledger
	alwaysFrontier   bool
	promptEstimators map[telemetry.Tier]PromptEstimator
	budget           BudgetSnapshot
	failed           bool
}

type execState struct {
	req        Request
	prompt     int64
	used       requestUsage
	selected   telemetry.Tier
	chain      []telemetry.Tier
	dispatched int64
}

func isTypedNil(v any) bool {
	if v == nil {
		return false
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

// NewRouter validates cfg and returns an Engine with independent budget counters.
func NewRouter(cfg Config) (*Engine, error) {
	if cfg.Policy.PerRequestMaxMicroUSD < 0 ||
		cfg.Policy.PerRunMaxMicroUSD < 0 ||
		cfg.Policy.PerRequestMaxTokens < 0 ||
		cfg.Policy.PerRunMaxTokens < 0 ||
		cfg.Policy.MaxRetries < 0 {
		return nil, fmt.Errorf("routing: negative budget policy value: %w", ErrInvalidInput)
	}
	if err := ValidateTiers(cfg.Tiers); err != nil {
		return nil, err
	}
	if cfg.Provider == nil || isTypedNil(cfg.Provider) {
		return nil, fmt.Errorf("routing: nil provider: %w", ErrInvalidInput)
	}

	ledger := cfg.Ledger
	if ledger == nil {
		ledger = telemetry.NewLedger()
	} else if isTypedNil(ledger) {
		return nil, fmt.Errorf("routing: nil ledger: %w", ErrInvalidInput)
	}

	tiers := slices.Clone(cfg.Tiers)
	index := make(map[telemetry.Tier]int, len(tiers))
	for i, tc := range tiers {
		index[tc.Tier] = i
	}

	for tier, estimator := range cfg.PromptEstimators {
		if _, ok := index[tier]; !ok || estimator == nil {
			return nil, fmt.Errorf("routing: invalid prompt estimator for tier %q: %w", tier, ErrInvalidInput)
		}
	}

	return &Engine{
		tiers:            tiers,
		index:            index,
		policy:           cfg.Policy,
		provider:         cfg.Provider,
		ledger:           ledger,
		alwaysFrontier:   cfg.AlwaysFrontier,
		promptEstimators: maps.Clone(cfg.PromptEstimators),
	}, nil
}

// Snapshot returns a point-in-time copy of the engine's budget accounting counters.
func (e *Engine) Snapshot() BudgetSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.budget
}

// Ledger returns the telemetry ledger used by the engine.
func (e *Engine) Ledger() telemetry.Ledger {
	return e.ledger
}
