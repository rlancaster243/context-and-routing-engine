package routing

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestMockHTTPDrift(t *testing.T) {
	tiers := testTiers(t)
	checkErrors := []error{
		ErrBudgetExceeded,
		ErrEscalatedUnresolved,
		ErrInvalidInput,
		ErrOverflow,
	}

	for _, name := range []string{"benchmark.json", "retries.json"} {
		file, err := LoadFixtures(fixturePath(name))
		if err != nil {
			t.Fatalf("LoadFixtures(%s): %v", name, err)
		}
		for _, scenario := range file.Scenarios {
			for _, entry := range scenario.Requests {
				name, seed, policy, entry := name, file.Seed, scenario.BudgetPolicy, entry
				t.Run(name+"/"+entry.Request.ID, func(t *testing.T) {
					scripts := map[string][]MockStep{entry.Request.ID: entry.ProviderScript}
					mockA, err := NewMockProvider(seed, tiers, scripts)
					if err != nil {
						t.Fatalf("NewMockProvider(A): %v", err)
					}
					mockB, err := NewMockProvider(seed, tiers, scripts)
					if err != nil {
						t.Fatalf("NewMockProvider(B): %v", err)
					}

					server := newDriftServer(t, mockB, entry.Request)
					defer server.Close()

					normal, err := NewOpenAIProvider(OpenAIConfig{
						BaseURL: server.URL,
						APIKey:  NewAPIKey("synthetic-test-key"),
						Models:  driftModels(),
						Client:  server.Client(),
						Timeout: 5 * time.Second,
					})
					if err != nil {
						t.Fatalf("NewOpenAIProvider(normal): %v", err)
					}
					short, err := NewOpenAIProvider(OpenAIConfig{
						BaseURL: server.URL,
						APIKey:  NewAPIKey("synthetic-test-key"),
						Models:  driftModels(),
						Client:  server.Client(),
						Timeout: 20 * time.Millisecond,
					})
					if err != nil {
						t.Fatalf("NewOpenAIProvider(short): %v", err)
					}

					httpProvider := providerFunc(func(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
						attempt, _ := AttemptFromContext(ctx)
						if attempt >= 1 && attempt <= int64(len(entry.ProviderScript)) && entry.ProviderScript[attempt-1].Outcome == "timeout" {
							return short.Complete(ctx, tier, req)
						}
						return normal.Complete(ctx, tier, req)
					})

					engineA, err := NewRouter(Config{
						Tiers:    tiers,
						Policy:   policy,
						Provider: mockA,
						Ledger:   telemetry.NewLedger(),
					})
					if err != nil {
						t.Fatalf("NewRouter(A): %v", err)
					}
					engineB, err := NewRouter(Config{
						Tiers:    tiers,
						Policy:   policy,
						Provider: httpProvider,
						Ledger:   telemetry.NewLedger(),
					})
					if err != nil {
						t.Fatalf("NewRouter(B): %v", err)
					}

					respA, _, errA := engineA.Execute(context.Background(), entry.Request, entry.Validator.Validate)
					respB, _, errB := engineB.Execute(context.Background(), entry.Request, entry.Validator.Validate)

					if respA.Content != respB.Content {
						t.Errorf("Content mismatch: mock=%q http=%q", respA.Content, respB.Content)
					}
					if respA.Tier != respB.Tier {
						t.Errorf("Tier mismatch: mock=%q http=%q", respA.Tier, respB.Tier)
					}
					if respA.Usage != respB.Usage {
						t.Errorf("Usage mismatch: mock=%+v http=%+v", respA.Usage, respB.Usage)
					}
					if respA.UsageMissing != respB.UsageMissing {
						t.Errorf("UsageMissing mismatch: mock=%v http=%v", respA.UsageMissing, respB.UsageMissing)
					}

					if (errA == nil) != (errB == nil) {
						t.Errorf("error presence mismatch: mock=%v http=%v", errA, errB)
					}
					if ExitCode(errA) != ExitCode(errB) {
						t.Errorf("ExitCode mismatch: mock=%d (%v) http=%d (%v)", ExitCode(errA), errA, ExitCode(errB), errB)
					}
					for _, target := range checkErrors {
						if errors.Is(errA, target) != errors.Is(errB, target) {
							t.Errorf("errors.Is(%v) mismatch: mock=%v (%v) http=%v (%v)", target, errors.Is(errA, target), errA, errors.Is(errB, target), errB)
						}
					}

					recsA, err := telemetry.ReadJSONL[telemetry.RoutingRecord](engineA.Ledger())
					if err != nil {
						t.Fatalf("ReadJSONL(A): %v", err)
					}
					recsB, err := telemetry.ReadJSONL[telemetry.RoutingRecord](engineB.Ledger())
					if err != nil {
						t.Fatalf("ReadJSONL(B): %v", err)
					}
					if len(recsA) != 1 || len(recsB) != 1 {
						t.Fatalf("expected 1 ledger record each, got mock=%d http=%d", len(recsA), len(recsB))
					}
					if recsB[0].LatencyMs < 0 {
						t.Errorf("HTTP record LatencyMs=%d, want >= 0", recsB[0].LatencyMs)
					}
					recsA[0].LatencyMs = 0
					recsB[0].LatencyMs = 0
					if !reflect.DeepEqual(recsA[0], recsB[0]) {
						t.Errorf("ledger record mismatch:\nmock=%+v\nhttp=%+v", recsA[0], recsB[0])
					}

					assertSettled(t, engineA)
					assertSettled(t, engineB)
				})
			}
		}
	}
}
