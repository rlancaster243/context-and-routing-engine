package routing

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func fixedPromptEstimate(tokens int64) PromptEstimator {
	return func(Request) (int64, error) { return tokens, nil }
}

func TestPromptEstimateByAttempt(t *testing.T) {
	fast, balanced, frontier := telemetry.TierFast, telemetry.TierBalanced, telemetry.TierFrontier
	for _, tc := range []struct {
		name                  string
		difficulty            Difficulty
		downgrade             bool
		estimates, dispatches []telemetry.Tier
	}{
		{"retry and escalate", DifficultyLow, false, []telemetry.Tier{fast, fast, balanced}, []telemetry.Tier{fast, fast, balanced}},
		{"downgrade", DifficultyHigh, true, []telemetry.Tier{frontier, balanced}, []telemetry.Tier{balanced}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := testRequest("tier-estimate")
			req.Difficulty = tc.difficulty
			tiers := testTiers(t)
			policy := testPolicy()
			policy.DowngradeOnCap = tc.downgrade
			if tc.downgrade {
				policy.PerRequestMaxTokens = req.MaxOutputTokens + 90
			}
			inputs := map[telemetry.Tier]int64{fast: 45, balanced: 90, frontier: 180}
			var engine *Engine
			var estimates, dispatches []telemetry.Tier
			estimators := make(map[telemetry.Tier]PromptEstimator)
			for tier, input := range inputs {
				estimators[tier] = func(Request) (int64, error) {
					if snap := engine.Snapshot(); snap.OutstandingReservations != 0 {
						t.Errorf("reservation active during estimation: %+v", snap)
					}
					estimates = append(estimates, tier)
					return input, nil
				}
			}
			provider := providerFunc(func(_ context.Context, tier telemetry.Tier, req Request) (Response, error) {
				dispatches = append(dispatches, tier)
				snap := engine.Snapshot()
				price := tiers[engine.index[tier]].Price()
				cost, err := telemetry.CalculateCostMicroUSD(telemetry.TokenUsage{
					InputTokens: inputs[tier], OutputTokens: req.MaxOutputTokens,
				}, price)
				if err != nil || snap.ReservedTokens != inputs[tier]+req.MaxOutputTokens ||
					snap.ReservedCostMicroUSD != cost || snap.OutstandingReservations != 1 {
					t.Errorf("reservation at %s = %+v, expected cost %d, pricing error %v", tier, snap, cost, err)
				}
				if tier == fast {
					return Response{}, HTTPError{StatusCode: 503}
				}
				return Response{Content: "OK", UsageMissing: true}, nil
			})
			var err error
			engine, err = NewRouter(Config{Tiers: tiers, Policy: policy, Provider: provider, PromptEstimators: estimators})
			if err != nil {
				t.Fatal(err)
			}
			clear(estimators)
			resp, rec, err := engine.Execute(context.Background(), req, nil)
			if err != nil || resp.Content != "OK" || resp.Tier != balanced {
				t.Fatalf("Execute = %+v, %v", resp, err)
			}
			if !slices.Equal(estimates, tc.estimates) || !slices.Equal(dispatches, tc.dispatches) {
				t.Errorf("estimates = %v, dispatches = %v, want %v and %v", estimates, dispatches, tc.estimates, tc.dispatches)
			}
			var wantInput int64
			for _, tier := range tc.dispatches {
				wantInput += inputs[tier]
			}
			if rec.InputTokens != wantInput {
				t.Errorf("settled input = %d, want %d", rec.InputTokens, wantInput)
			}
			assertSettled(t, engine)
		})
	}
}

func TestOpenAIPromptEstimatorPrecedence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Omitting usage settles the reservation and exposes its input count.
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
	}))
	defer server.Close()

	fast := telemetry.TierFast
	overrides := map[telemetry.Tier]PromptEstimator{fast: fixedPromptEstimate(120)}
	provider, err := NewOpenAIProvider(OpenAIConfig{
		BaseURL: server.URL, Client: server.Client(), Models: driftModels(), PromptEstimators: overrides,
	})
	if err != nil {
		t.Fatal(err)
	}
	overrides[fast] = fixedPromptEstimate(240)
	wrapper := providerFunc(provider.Complete)
	embedding := struct{ *OpenAIProvider }{provider}
	for _, tc := range []struct {
		name     string
		provider Provider
		override PromptEstimator
		want     int64
	}{
		{"provider override", provider, nil, 120},
		{"embedded provider", embedding, nil, 120},
		{"router override", provider, fixedPromptEstimate(90), 90},
		{"wrapper delegation", wrapper, provider.PromptEstimator(fast), 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: tc.provider}
			if tc.override != nil {
				cfg.PromptEstimators = map[telemetry.Tier]PromptEstimator{fast: tc.override}
			}
			engine, err := NewRouter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			_, rec, err := engine.Execute(context.Background(), testRequest("precedence"), nil)
			if err != nil || rec.InputTokens != tc.want {
				t.Fatalf("settled input = %d, %v, want %d", rec.InputTokens, err, tc.want)
			}
		})
	}
}

func TestPromptEstimatorWithNilEmbeddedProvider(t *testing.T) {
	engine, err := NewRouter(Config{
		Tiers: testTiers(t), Policy: testPolicy(), Provider: struct{ *OpenAIProvider }{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = engine.Execute(context.Background(), testRequest("nil-embedded-provider"), nil)
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Execute returned %v, want ErrInvalidInput", err)
	}
	assertSettled(t, engine)
}

func TestMockDefaultReservation(t *testing.T) {
	tiers := testTiers(t)
	provider, err := NewMockProvider(42, tiers, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewRouter(Config{Tiers: tiers, Policy: testPolicy(), Provider: provider})
	if err != nil {
		t.Fatal(err)
	}
	req := testRequest("mock-estimate")
	prompt, err := PromptTokens(req)
	if err != nil {
		t.Fatal(err)
	}
	res, err := engine.reserve(&execState{req: req, prompt: prompt}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.input != prompt || res.tokens != prompt+req.MaxOutputTokens {
		t.Errorf("reservation = %+v, want %d input and %d total", res, prompt, prompt+req.MaxOutputTokens)
	}
}

func TestPromptEstimatorErrors(t *testing.T) {
	tiers := testTiers(t)
	provider := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		t.Error("unexpected dispatch")
		return Response{}, nil
	})
	balanced := telemetry.TierBalanced
	for _, estimators := range []map[telemetry.Tier]PromptEstimator{
		{balanced: nil},
		{"unknown": fixedPromptEstimate(20)},
	} {
		if _, err := NewRouter(Config{Tiers: tiers, Provider: provider, PromptEstimators: estimators}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("NewRouter returned %v, want ErrInvalidInput", err)
		}
		if _, err := NewOpenAIProvider(OpenAIConfig{BaseURL: "http://example.invalid", Models: driftModels(), PromptEstimators: estimators}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("NewOpenAIProvider returned %v, want ErrInvalidInput", err)
		}
	}
	customErr := errors.New("synthetic estimate failure")
	for _, tc := range []struct {
		name      string
		estimator PromptEstimator
		want      error
	}{
		{"negative", fixedPromptEstimate(-1), ErrInvalidInput},
		{"overflow", fixedPromptEstimate(math.MaxInt64), ErrOverflow},
		{"caller error", func(Request) (int64, error) { return 0, customErr }, ErrInvalidInput},
		{"caller budget error", func(Request) (int64, error) { return 0, ErrBudgetExceeded }, ErrBudgetExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := testPolicy()
			policy.DowngradeOnCap = true
			engine, err := NewRouter(Config{
				Tiers: tiers, Policy: policy, Provider: provider,
				PromptEstimators: map[telemetry.Tier]PromptEstimator{balanced: tc.estimator},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := testRequest("estimator-error")
			req.Difficulty = DifficultyMedium
			_, rec, err := engine.Execute(context.Background(), req, nil)
			if !errors.Is(err, tc.want) {
				t.Errorf("Execute returned %v, want %v", err, tc.want)
			}
			if tc.name == "caller error" && (!errors.Is(err, customErr) || rec.FailureReason != ErrInvalidInput.Error()) {
				t.Errorf("custom error = %v, failure reason = %q", err, rec.FailureReason)
			}
			if snap := engine.Snapshot(); snap != (BudgetSnapshot{}) {
				t.Errorf("budget changed after estimator error: %+v", snap)
			}
		})
	}
}

func TestPromptEstimatorContextErrors(t *testing.T) {
	for _, tc := range []struct {
		err      error
		exitCode int
	}{
		{context.Canceled, 1},
		{context.DeadlineExceeded, 2},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			provider := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
				t.Fatal("unexpected dispatch")
				return Response{}, nil
			})
			engine, err := NewRouter(Config{
				Tiers: testTiers(t), Policy: testPolicy(), Provider: provider,
				PromptEstimators: map[telemetry.Tier]PromptEstimator{
					telemetry.TierFast: func(Request) (int64, error) { return 0, tc.err },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := testRequest("estimator-context-error")
			req.Difficulty = DifficultyLow
			_, _, err = engine.Execute(context.Background(), req, nil)
			if !errors.Is(err, tc.err) || errors.Is(err, ErrInvalidInput) {
				t.Errorf("Execute returned %v, want %v without ErrInvalidInput", err, tc.err)
			}
			if got := ExitCode(err); got != tc.exitCode {
				t.Errorf("ExitCode(%v) = %d, want %d", err, got, tc.exitCode)
			}
		})
	}
}

func TestDefaultOpenAIPromptEstimatorWithoutSystemPrefix(t *testing.T) {
	req := Request{Messages: []Message{{Role: "user", Content: "abc"}, {Role: "assistant"}}}
	if got, err := DefaultOpenAIPromptEstimator(req); got != 150 || err != nil {
		t.Errorf("estimate = %d, %v, want 150", got, err)
	}
}

func TestNewPromptEstimator(t *testing.T) {
	for _, args := range [][4]int64{{-1, 0, 1, 1}, {0, -1, 1, 1}, {0, 0, -1, 1}, {0, 0, 1, 0}, {0, 0, 1, -1}} {
		if _, err := NewPromptEstimator(args[0], args[1], args[2], args[3]); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("NewPromptEstimator(%v) = %v", args, err)
		}
	}
	req := Request{SystemPrefix: "é", Messages: []Message{{Content: "12345"}}}
	for _, tc := range []struct {
		args [4]int64
		want int64
		err  error
	}{
		{[4]int64{100, 24, 2, 1}, 154, nil},
		{[4]int64{3, 4, 1, 2}, 13, nil},
		{[4]int64{3, 4, 0, 2}, 11, nil},
		{[4]int64{0, 0, math.MaxInt64, math.MaxInt64}, 3, nil},
		{[4]int64{0, 0, math.MaxInt64, 2}, 0, ErrOverflow},
		{[4]int64{math.MaxInt64, 0, 1, 1}, 0, ErrOverflow},
		{[4]int64{0, math.MaxInt64, 0, 1}, 0, ErrOverflow},
	} {
		estimate, err := NewPromptEstimator(tc.args[0], tc.args[1], tc.args[2], tc.args[3])
		if err != nil {
			t.Fatal(err)
		}
		if got, err := estimate(req); got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("estimate with %v = %d, %v, want %d, %v", tc.args, got, err, tc.want, tc.err)
		}
	}
	if got, err := StrictOpenAIPromptEstimator(req); got != 155 || err != nil {
		t.Errorf("strict estimate = %d, %v, want 155", got, err)
	}
}
