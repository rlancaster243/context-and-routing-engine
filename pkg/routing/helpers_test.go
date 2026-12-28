package routing

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func fixturePath(name string) string {
	return filepath.Join("..", "..", "testdata", "routing", name)
}

func testTiers(t *testing.T) []TierConfig {
	t.Helper()
	tiers, _, err := LoadTiers(fixturePath("tiers.json"))
	if err != nil {
		t.Fatalf("LoadTiers: %v", err)
	}
	return tiers
}

func testRequest(id string) Request {
	return Request{
		ID:              id,
		SystemPrefix:    "Answer with synthetic text.",
		Messages:        []Message{{Role: "user", Content: "Return the synthetic token."}},
		Difficulty:      "low",
		Risk:            "low",
		MaxCostMicroUSD: 100000,
		MaxOutputTokens: 128,
	}
}

func testPolicy() BudgetPolicy {
	return BudgetPolicy{
		PerRequestMaxMicroUSD: 100000,
		PerRunMaxMicroUSD:     5000000,
		PerRequestMaxTokens:   10000,
		PerRunMaxTokens:       100000,
		MaxRetries:            1,
	}
}

func assertSettled(t *testing.T, e *Engine) {
	t.Helper()
	records, err := telemetry.ReadJSONL[telemetry.RoutingRecord](e.Ledger())
	if err != nil {
		t.Fatalf("ReadJSONL: %v", err)
	}

	var totalCost, totalTokens, totalIn, totalCached, totalOut int64
	for _, rec := range records {
		totalCost += rec.CostMicroUSD
		totalIn += rec.InputTokens
		totalCached += rec.CachedTokens
		totalOut += rec.OutputTokens
		totalTokens += rec.InputTokens + rec.OutputTokens
	}

	snap := e.Snapshot()
	if snap.SettledCostMicroUSD != totalCost {
		t.Errorf("SettledCostMicroUSD = %d, want %d", snap.SettledCostMicroUSD, totalCost)
	}
	if snap.SettledTokens != totalTokens {
		t.Errorf("SettledTokens = %d, want %d", snap.SettledTokens, totalTokens)
	}
	if snap.SettledInputTokens != totalIn {
		t.Errorf("SettledInputTokens = %d, want %d", snap.SettledInputTokens, totalIn)
	}
	if snap.SettledCachedTokens != totalCached {
		t.Errorf("SettledCachedTokens = %d, want %d", snap.SettledCachedTokens, totalCached)
	}
	if snap.SettledOutputTokens != totalOut {
		t.Errorf("SettledOutputTokens = %d, want %d", snap.SettledOutputTokens, totalOut)
	}
	if snap.ReservedCostMicroUSD != 0 {
		t.Errorf("ReservedCostMicroUSD = %d, want 0", snap.ReservedCostMicroUSD)
	}
	if snap.ReservedTokens != 0 {
		t.Errorf("ReservedTokens = %d, want 0", snap.ReservedTokens)
	}
	if snap.OutstandingReservations != 0 {
		t.Errorf("OutstandingReservations = %d, want 0", snap.OutstandingReservations)
	}
}

type providerFunc func(context.Context, telemetry.Tier, Request) (Response, error)

func (f providerFunc) Complete(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
	return f(ctx, tier, req)
}
