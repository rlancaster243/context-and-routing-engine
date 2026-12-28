package routing

import (
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// FixtureValidator checks that a response contains exact required content.
type FixtureValidator struct {
	RequiredContent string `json:"required_content"`
}

// Validate returns nil if resp.Content equals RequiredContent, or an error wrapping ErrValidation.
func (v FixtureValidator) Validate(resp Response) error {
	if resp.Content == v.RequiredContent {
		return nil
	}
	return fmt.Errorf("%w: content mismatch: got %q, want %q", ErrValidation, resp.Content, v.RequiredContent)
}

// FixtureExpected describes expected routing outcomes for a fixture request.
type FixtureExpected struct {
	Status        string           `json:"status"`
	InitialTier   *telemetry.Tier  `json:"initial_tier"`
	SelectedTier  *telemetry.Tier  `json:"selected_tier"`
	FallbackChain []telemetry.Tier `json:"fallback_chain"`
	Succeeded     *bool            `json:"succeeded"`
	Error         *string          `json:"error"`
	ExitCode      *int             `json:"exit_code"`
	CostMicroUSD  *int64           `json:"cost_micro_usd"`
	LatencyMs     *int64           `json:"latency_ms"`
}

// FixtureRequest pairs a routing request with its validator, mock provider script, and expectations.
type FixtureRequest struct {
	Request        Request          `json:"Request"`
	Validator      FixtureValidator `json:"validator"`
	ProviderScript []MockStep       `json:"provider_script"`
	Expected       FixtureExpected  `json:"expected"`
}

// FixtureInvalidInput defines malformed input cases for negative fixture tests.
type FixtureInvalidInput struct {
	Target string       `json:"target"`
	Raw    string       `json:"raw"`
	Tiers  []TierConfig `json:"tiers,omitempty"`
}

// FixtureInvariants specifies concurrency and budget invariants expected for a scenario.
type FixtureInvariants struct {
	BindingCap            string `json:"binding_cap"`
	BindingCapValue       int64  `json:"binding_cap_value"`
	ReservationPerRequest struct {
		CostMicroUSD int64 `json:"cost_micro_usd"`
		Tokens       int64 `json:"tokens"`
	} `json:"reservation_per_request"`
	MaxAdmittedRequests                   int    `json:"max_admitted_requests"`
	AdmittedReservationsNeverExceedCap    bool   `json:"admitted_reservations_never_exceed_cap"`
	ExcessRequests                        string `json:"excess_requests"`
	FinalSettledCountersEqualLedgerTotals bool   `json:"final_settled_counters_equal_ledger_totals"`
	OutstandingReservationsAtEnd          int    `json:"outstanding_reservations_at_end"`
	ReportOrder                           string `json:"report_order"`
}

// FixtureScenario groups a budget policy, requests, and expectations into a test scenario.
type FixtureScenario struct {
	ScenarioID       string               `json:"scenario_id"`
	Concurrent       bool                 `json:"concurrent"`
	BudgetPolicy     BudgetPolicy         `json:"BudgetPolicy"`
	Requests         []FixtureRequest     `json:"requests"`
	ExpectedExitCode int                  `json:"expected_exit_code"`
	InvalidInput     *FixtureInvalidInput `json:"invalid_input,omitempty"`
	Invariants       *FixtureInvariants   `json:"invariants,omitempty"`
}

// Scripts returns a non-nil map of mock provider steps keyed by request ID.
func (s FixtureScenario) Scripts() map[string][]MockStep {
	scripts := make(map[string][]MockStep, len(s.Requests))
	for _, req := range s.Requests {
		scripts[req.Request.ID] = req.ProviderScript
	}
	return scripts
}

// FixtureFile represents the top-level routing fixture document.
type FixtureFile struct {
	Seed      int64             `json:"seed"`
	Synthetic bool              `json:"synthetic"`
	Scenarios []FixtureScenario `json:"scenarios"`
}
