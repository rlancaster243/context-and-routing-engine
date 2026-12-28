package routing

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestConcurrentBudgetFixtures(t *testing.T) {
	tiers := testTiers(t)
	file, err := LoadFixtures(fixturePath("budgets.json"))
	if err != nil {
		t.Fatalf("LoadFixtures(budgets.json): %v", err)
	}

	concurrentCount := 0
	for _, sc := range file.Scenarios {
		if !sc.Concurrent {
			continue
		}
		concurrentCount++
		sc := sc
		t.Run(sc.ScenarioID, func(t *testing.T) {
			if sc.Invariants == nil {
				t.Fatalf("scenario %s missing invariants", sc.ScenarioID)
			}
			mock, err := NewMockProvider(file.Seed, tiers, sc.Scripts())
			if err != nil {
				t.Fatalf("NewMockProvider: %v", err)
			}

			policy := sc.BudgetPolicy
			var engine *Engine
			var lockHeld atomic.Bool
			var capViolation atomic.Bool

			wrapped := providerFunc(func(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
				acquired := false
				for i := 0; i < 1000; i++ {
					if engine.mu.TryLock() {
						engine.mu.Unlock()
						acquired = true
						break
					}
					if i%50 == 49 {
						time.Sleep(time.Millisecond)
					} else {
						runtime.Gosched()
					}
				}
				if !acquired {
					lockHeld.Store(true)
				} else {
					snap := engine.Snapshot()
					if (policy.PerRunMaxMicroUSD > 0 && snap.SettledCostMicroUSD+snap.ReservedCostMicroUSD > policy.PerRunMaxMicroUSD) ||
						(policy.PerRunMaxTokens > 0 && snap.SettledTokens+snap.ReservedTokens > policy.PerRunMaxTokens) {
						capViolation.Store(true)
					}
				}
				return mock.Complete(ctx, tier, req)
			})

			engine, err = NewRouter(Config{
				Tiers:    tiers,
				Policy:   policy,
				Provider: wrapped,
				Ledger:   telemetry.NewLedger(),
			})
			if err != nil {
				t.Fatalf("NewRouter: %v", err)
			}

			type callResult struct {
				rec telemetry.RoutingRecord
				err error
			}
			results := make([]callResult, len(sc.Requests))
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i, fr := range sc.Requests {
				wg.Add(1)
				go func(idx int, freq FixtureRequest) {
					defer wg.Done()
					<-start
					_, rec, execErr := engine.Execute(context.Background(), freq.Request, freq.Validator.Validate)
					results[idx] = callResult{rec: rec, err: execErr}
				}(i, fr)
			}
			close(start)
			wg.Wait()

			if lockHeld.Load() {
				t.Errorf("router held engine.mu during provider call")
			}
			if capViolation.Load() {
				t.Errorf("Settled+Reserved exceeded per-run cap during provider call")
			}

			var successes, rejected int
			for i, res := range results {
				if res.err == nil {
					successes++
					if !res.rec.Succeeded {
						t.Errorf("request %d: err == nil but rec.Succeeded = false", i)
					}
				} else {
					rejected++
					if !errors.Is(res.err, ErrBudgetExceeded) {
						t.Errorf("request %d: err = %v, want ErrBudgetExceeded", i, res.err)
					}
				}
			}
			if successes > sc.Invariants.MaxAdmittedRequests {
				t.Errorf("successes = %d, want <= %d", successes, sc.Invariants.MaxAdmittedRequests)
			}
			if rejected == 0 {
				t.Errorf("expected at least one rejected request, got 0")
			}

			snap := engine.Snapshot()
			if policy.PerRunMaxMicroUSD > 0 && snap.SettledCostMicroUSD > policy.PerRunMaxMicroUSD {
				t.Errorf("SettledCostMicroUSD = %d, want <= %d", snap.SettledCostMicroUSD, policy.PerRunMaxMicroUSD)
			}
			if policy.PerRunMaxTokens > 0 && snap.SettledTokens > policy.PerRunMaxTokens {
				t.Errorf("SettledTokens = %d, want <= %d", snap.SettledTokens, policy.PerRunMaxTokens)
			}
			assertSettled(t, engine)
		})
	}
	if concurrentCount == 0 {
		t.Fatalf("no concurrent scenarios found in budgets.json")
	}
}

func TestConcurrentRetriesAndFailures(t *testing.T) {
	tiers := testTiers(t)

	cases := []struct {
		name     string
		costCap  int64
		tokenCap int64
	}{
		{name: "cost_cap", costCap: 106 * 48},
		{name: "token_cap", tokenCap: 142 * 48},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			policy := testPolicy()
			// Keep retries on the fast tier so every attempt costs the same.
			policy.MaxRetries = 100
			policy.DowngradeOnCap = false
			if tc.costCap > 0 {
				policy.PerRunMaxMicroUSD = tc.costCap
			}
			if tc.tokenCap > 0 {
				policy.PerRunMaxTokens = tc.tokenCap
			}

			const totalReqs = 32
			reqs := make([]Request, totalReqs)
			for i := 0; i < totalReqs; i++ {
				reqs[i] = testRequest(fmt.Sprintf("retry-req-%02d", i))
			}

			var engine *Engine
			var calls atomic.Int64
			var capViolation atomic.Bool
			var arrived atomic.Int64
			allFirst := make(chan struct{})

			prov := providerFunc(func(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
				calls.Add(1)
				snap := engine.Snapshot()
				if (policy.PerRunMaxMicroUSD > 0 && snap.SettledCostMicroUSD+snap.ReservedCostMicroUSD > policy.PerRunMaxMicroUSD) ||
					(policy.PerRunMaxTokens > 0 && snap.SettledTokens+snap.ReservedTokens > policy.PerRunMaxTokens) {
					capViolation.Store(true)
				}
				attempt, _ := AttemptFromContext(ctx)
				if attempt == 1 {
					if arrived.Add(1) == totalReqs {
						close(allFirst)
					}
					select {
					case <-allFirst:
					case <-time.After(10 * time.Second):
						t.Errorf("timed out waiting for concurrent initial attempts")
						return Response{UsageMissing: true}, ErrTimeout
					}
					return Response{Usage: telemetry.TokenUsage{InputTokens: 14, OutputTokens: 128}}, ErrTimeout
				}
				return Response{UsageMissing: true}, ErrTimeout
			})

			var err error
			engine, err = NewRouter(Config{
				Tiers:    tiers,
				Policy:   policy,
				Provider: prov,
				Ledger:   telemetry.NewLedger(),
			})
			if err != nil {
				t.Fatalf("NewRouter: %v", err)
			}

			type callResult struct {
				rec telemetry.RoutingRecord
				err error
			}
			results := make([]callResult, totalReqs)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < totalReqs; i++ {
				wg.Add(1)
				go func(idx int, req Request) {
					defer wg.Done()
					<-start
					_, rec, execErr := engine.Execute(context.Background(), req, nil)
					results[idx] = callResult{rec: rec, err: execErr}
				}(i, reqs[i])
			}
			close(start)
			wg.Wait()

			if capViolation.Load() {
				t.Errorf("Settled+Reserved exceeded per-run cap during provider call")
			}

			var budgetRejected int
			for _, res := range results {
				if errors.Is(res.err, ErrBudgetExceeded) {
					budgetRejected++
				}
			}
			if budgetRejected == 0 {
				t.Errorf("expected at least one ErrBudgetExceeded, got 0")
			}
			if totalCalls := calls.Load(); totalCalls != 48 {
				t.Errorf("totalCalls = %d, want 48 (32 initial attempts and 16 retries)", totalCalls)
			}

			snap := engine.Snapshot()
			if snap.SettledCostMicroUSD > policy.PerRunMaxMicroUSD {
				t.Errorf("SettledCostMicroUSD = %d, want <= %d", snap.SettledCostMicroUSD, policy.PerRunMaxMicroUSD)
			}
			if snap.SettledTokens > policy.PerRunMaxTokens {
				t.Errorf("SettledTokens = %d, want <= %d", snap.SettledTokens, policy.PerRunMaxTokens)
			}
			assertSettled(t, engine)

			records, err := telemetry.ReadJSONL[telemetry.RoutingRecord](engine.Ledger())
			if err != nil {
				t.Fatalf("ReadJSONL: %v", err)
			}
			if len(records) != totalReqs {
				t.Errorf("ledger record count = %d, want %d", len(records), totalReqs)
			}
		})
	}
}
