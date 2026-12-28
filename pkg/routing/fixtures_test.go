package routing

import (
	"context"
	"slices"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestSequentialFixtures(t *testing.T) {
	tiers := testTiers(t)
	files := []string{"benchmark.json", "retries.json", "budgets.json"}

	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			file, err := LoadFixtures(fixturePath(name))
			if err != nil {
				t.Fatalf("LoadFixtures(%s): %v", name, err)
			}

			for _, sc := range file.Scenarios {
				if sc.Concurrent {
					continue
				}
				t.Run(sc.ScenarioID, func(t *testing.T) {
					provider, err := NewMockProvider(file.Seed, tiers, sc.Scripts())
					if err != nil {
						t.Fatalf("NewMockProvider: %v", err)
					}
					engine, err := NewRouter(Config{
						Tiers:    tiers,
						Policy:   sc.BudgetPolicy,
						Provider: provider,
						Ledger:   telemetry.NewLedger(),
					})
					if err != nil {
						t.Fatalf("NewRouter: %v", err)
					}

					var maxExitCode int
					for _, entry := range sc.Requests {
						_, rec, execErr := engine.Execute(context.Background(), entry.Request, entry.Validator.Validate)
						code := assertFixtureExpected(t, entry, rec, execErr)
						if code > maxExitCode {
							maxExitCode = code
						}
					}

					if maxExitCode != sc.ExpectedExitCode {
						t.Errorf("scenario exit code = %d, want %d", maxExitCode, sc.ExpectedExitCode)
					}
					assertSettled(t, engine)
				})
			}
		})
	}
}

func assertFixtureExpected(t *testing.T, entry FixtureRequest, rec telemetry.RoutingRecord, execErr error) int {
	t.Helper()
	id := entry.Request.ID
	exp := entry.Expected

	if exp.InitialTier != nil {
		gotInit, err := InitialTier(entry.Request.Difficulty, entry.Request.Risk)
		if err != nil {
			t.Errorf("%s: InitialTier error = %v", id, err)
		} else if gotInit != *exp.InitialTier {
			t.Errorf("%s: InitialTier = %q, want %q", id, gotInit, *exp.InitialTier)
		}
	}

	var wantTier telemetry.Tier
	if exp.SelectedTier != nil {
		wantTier = *exp.SelectedTier
	}
	if rec.SelectedTier != wantTier {
		t.Errorf("%s: SelectedTier = %q, want %q", id, rec.SelectedTier, wantTier)
	}

	if !slices.Equal(rec.FallbackChain, exp.FallbackChain) {
		t.Errorf("%s: FallbackChain = %v, want %v", id, rec.FallbackChain, exp.FallbackChain)
	}

	if exp.Succeeded != nil && rec.Succeeded != *exp.Succeeded {
		t.Errorf("%s: Succeeded = %v, want %v", id, rec.Succeeded, *exp.Succeeded)
	}

	if exp.Error == nil {
		if execErr != nil {
			t.Errorf("%s: Execute error = %v, want nil", id, execErr)
		}
		if rec.FailureReason != "" {
			t.Errorf("%s: FailureReason = %q, want empty", id, rec.FailureReason)
		}
	} else {
		if execErr == nil {
			t.Errorf("%s: Execute error = nil, want %q", id, *exp.Error)
		}
		if rec.FailureReason != *exp.Error {
			t.Errorf("%s: FailureReason = %q, want %q", id, rec.FailureReason, *exp.Error)
		}
	}

	code := ExitCode(execErr)
	if exp.ExitCode != nil && code != *exp.ExitCode {
		t.Errorf("%s: ExitCode = %d, want %d", id, code, *exp.ExitCode)
	}
	if exp.CostMicroUSD != nil && rec.CostMicroUSD != *exp.CostMicroUSD {
		t.Errorf("%s: CostMicroUSD = %d, want %d", id, rec.CostMicroUSD, *exp.CostMicroUSD)
	}
	if exp.LatencyMs != nil && rec.LatencyMs != *exp.LatencyMs {
		t.Errorf("%s: LatencyMs = %d, want %d", id, rec.LatencyMs, *exp.LatencyMs)
	}

	return code
}
