package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type replayUsage struct {
	input, cached, output int64
}

func TestOpenAIReservationReplay(t *testing.T) {
	cases := []struct {
		difficulty       Difficulty
		risk             RiskClass
		tier             telemetry.Tier
		prompt, answer   string
		tiered, frontier replayUsage
	}{
		{DifficultyLow, RiskLow, telemetry.TierFast, "Compute 48 + 37. Reply with only the integer.", "85", replayUsage{42, 0, 3}, replayUsage{123, 64, 68}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "Compute 144 / 12. Reply with only the integer.", "12", replayUsage{43, 16, 3}, replayUsage{123, 64, 257}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "How many letters are in the word \"telemetry\"? Reply with only the integer.", "9", replayUsage{0, 0, 0}, replayUsage{126, 64, 109}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "Convert the string \"blue_whale\" to UPPERCASE. Reply with only that string.", "BLUE_WHALE", replayUsage{47, 16, 5}, replayUsage{130, 64, 95}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "What is the 3rd element (1-indexed) of [alpha, beta, gamma, delta]? Reply with only the word.", "GAMMA", replayUsage{55, 16, 2}, replayUsage{138, 64, 71}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "Compute 9 * 13. Reply with only the integer.", "117", replayUsage{41, 16, 4}, replayUsage{123, 64, 58}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "What HTTP status code means Too Many Requests? Reply with only the 3-digit integer.", "429", replayUsage{45, 16, 4}, replayUsage{128, 64, 38}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "Extract the port number from \"https://api.example.com:8443/v1/health\". Reply with only the integer.", "8443", replayUsage{54, 0, 5}, replayUsage{135, 64, 58}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "Compute 250 - 89. Reply with only the integer.", "161", replayUsage{43, 16, 4}, replayUsage{123, 64, 57}},
		{DifficultyLow, RiskLow, telemetry.TierFast, "In CSV row \"id,region,cost\\n7,us-east,420\", what is the region? Reply with only the region.", "US-EAST", replayUsage{57, 16, 3}, replayUsage{138, 64, 82}},
		{DifficultyMedium, RiskLow, telemetry.TierBalanced, "A server processes 18 requests per second. How many requests does it process in 2 minutes and 10 seconds? Reply with only the integer.", "2340", replayUsage{74, 0, 35}, replayUsage{140, 64, 41}},
		{DifficultyMedium, RiskLow, telemetry.TierBalanced, "Given Go slice s := []int{3, 8, 2, 11, 5}, what is the sum of the even numbers? Reply with only the integer.", "10", replayUsage{81, 0, 27}, replayUsage{147, 64, 60}},
		{DifficultyMedium, RiskLow, telemetry.TierBalanced, "If 1 USD = 1,000,000 microUSD and 400 tokens cost 300,000 microUSD per 1,000,000 tokens, what is the cost in microUSD? Reply with only the integer.", "120", replayUsage{91, 0, 248}, replayUsage{157, 64, 131}},
		{DifficultyLow, RiskMedium, telemetry.TierBalanced, "A batch has 5 items with latencies [12, 45, 19, 88, 31] ms. What is the median latency in ms? Reply with only the integer.", "31", replayUsage{84, 0, 25}, replayUsage{150, 64, 37}},
		{DifficultyMedium, RiskMedium, telemetry.TierBalanced, "Start with x=5. Loop i from 1 to 4: x = x + i*2. What is final x? Reply with only the integer.", "25", replayUsage{78, 0, 52}, replayUsage{144, 64, 73}},
		{DifficultyMedium, RiskLow, telemetry.TierBalanced, "A cache gets 340 hits and 60 misses. What is the hit rate percentage as an integer? Reply with only the integer.", "85", replayUsage{71, 0, 37}, replayUsage{137, 64, 40}},
		{DifficultyLow, RiskMedium, telemetry.TierBalanced, "What is 2^10 - 2^7? Reply with only the integer.", "896", replayUsage{62, 0, 32}, replayUsage{128, 64, 40}},
		{DifficultyMedium, RiskMedium, telemetry.TierBalanced, "Three workers finish 90 tasks in 6 minutes at equal constant speed. How many tasks do 5 workers finish in 4 minutes? Reply with only the integer.", "100", replayUsage{78, 0, 58}, replayUsage{144, 64, 74}},
		{DifficultyHigh, RiskLow, telemetry.TierFrontier, "Find the smallest positive integer n such that n mod 3 = 2, n mod 5 = 3, and n mod 7 = 2. Reply with only the integer.", "23", replayUsage{149, 64, 162}, replayUsage{149, 64, 184}},
		{DifficultyHigh, RiskMedium, telemetry.TierFrontier, "A SHA-256 hex digest is 64 hex chars. If we keep the first 16 hex chars, how many bits of entropy is that? Reply with only the integer.", "64", replayUsage{146, 64, 35}, replayUsage{146, 64, 55}},
		{DifficultyLow, RiskHigh, telemetry.TierFrontier, "A budget cap is 5000 microUSD. Four concurrent requests each reserve 1400 microUSD atomically before dispatch. At most how many requests can be admitted simultaneously? Reply with only the integer.", "3", replayUsage{151, 64, 131}, replayUsage{151, 64, 148}},
		{DifficultyHigh, RiskHigh, telemetry.TierFrontier, "In a binary tree with 15 nodes that is completely full, how many leaf nodes are there? Reply with only the integer.", "8", replayUsage{136, 64, 155}, replayUsage{136, 64, 176}},
		{DifficultyHigh, RiskLow, telemetry.TierFrontier, "Compute the sum of all prime numbers strictly between 10 and 30. Reply with only the integer.", "112", replayUsage{131, 64, 106}, replayUsage{131, 64, 89}},
		{DifficultyMedium, RiskHigh, telemetry.TierFrontier, "A token bucket starts full with 100 tokens, refills at 15 tokens/sec, and a burst consumes 70 tokens at t=0 then 55 tokens at t=2s. How many tokens remain immediately after t=2s? Reply with only the integer.", "5", replayUsage{166, 64, 319}, replayUsage{166, 64, 191}},
	}
	for i, tc := range cases {
		req := Request{
			SystemPrefix: "Answer accurately. Reply with ONLY the final answer value, nothing else.",
			Messages:     []Message{{Role: "user", Content: tc.prompt}},
			Difficulty:   tc.difficulty,
			Risk:         tc.risk,
		}
		if tc.tiered.input != 0 {
			t.Run(fmt.Sprintf("task-%02d/tiered", i+1), func(t *testing.T) {
				replayReservation(t, req, tc.tier, false, tc.tiered, tc.answer)
			})
		}
		t.Run(fmt.Sprintf("task-%02d/frontier", i+1), func(t *testing.T) {
			replayReservation(t, req, telemetry.TierFrontier, true, tc.frontier, tc.answer)
		})
	}
}

func TestOpenAIMultiMessageReservation(t *testing.T) {
	req := Request{
		SystemPrefix: strings.Repeat("a", 188),
		Messages:     make([]Message, 12),
		Difficulty:   DifficultyLow,
		Risk:         RiskLow,
	}
	for i := range req.Messages {
		req.Messages[i] = Message{Role: "user", Content: strings.Repeat("b", 172)}
	}
	req.Messages[0].Content += strings.Repeat("c", 32)
	if got, err := PromptTokens(req); got != 571 || err != nil {
		t.Fatalf("PromptTokens = %d, %v, want 571", got, err)
	}
	if got, err := DefaultOpenAIPromptEstimator(req); got != 1554 || err != nil {
		t.Fatalf("estimate = %d, %v, want 1554", got, err)
	}
	replayReservation(t, req, telemetry.TierFast, false, replayUsage{input: 961, output: 64}, "OK")
}

func replayReservation(t *testing.T, req Request, tier telemetry.Tier, alwaysFrontier bool, usage replayUsage, answer string) {
	t.Helper()
	replayWithEstimator(t, req, tier, alwaysFrontier, usage, answer, nil, []int64{64, 128, 256, 320, 1024})
}

func replayWithEstimator(t *testing.T, req Request, tier telemetry.Tier, alwaysFrontier bool, usage replayUsage, answer string, strict PromptEstimator, limits []int64) {
	t.Helper()
	messages := len(req.Messages)
	if req.SystemPrefix != "" {
		messages++
	}
	prices := map[telemetry.Tier]TierConfig{
		telemetry.TierFast:     {Tier: telemetry.TierFast, InputMicroUSDPerMillion: 100000, CachedInputMicroUSDPerMillion: 100000, OutputMicroUSDPerMillion: 300000},
		telemetry.TierBalanced: {Tier: telemetry.TierBalanced, InputMicroUSDPerMillion: 300000, CachedInputMicroUSDPerMillion: 6000, OutputMicroUSDPerMillion: 1200000},
		telemetry.TierFrontier: {Tier: telemetry.TierFrontier, InputMicroUSDPerMillion: 3000000, CachedInputMicroUSDPerMillion: 300000, OutputMicroUSDPerMillion: 15000000},
	}
	models := driftModels()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload openAIRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if payload.Model != models[tier] || payload.MaxTokens < usage.output || (req.MaxOutputTokens != 0 && payload.MaxTokens != req.MaxOutputTokens) || len(payload.Messages) != messages {
			t.Errorf("unexpected request for model %s with %d output tokens and %d messages", payload.Model, payload.MaxTokens, len(payload.Messages))
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"content": answer}}},
			"usage": map[string]any{
				"prompt_tokens":         usage.input,
				"completion_tokens":     usage.output,
				"prompt_tokens_details": map[string]int64{"cached_tokens": usage.cached},
			},
		}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()
	provider, err := NewOpenAIProvider(OpenAIConfig{BaseURL: server.URL, Models: models, Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}

	estimator := DefaultOpenAIPromptEstimator
	var overrides map[telemetry.Tier]PromptEstimator
	if strict != nil {
		estimator = strict
		overrides = map[telemetry.Tier]PromptEstimator{tier: strict}
	}
	input, err := estimator(req)
	if err != nil {
		t.Fatal(err)
	}
	if strict == nil && 4*input < 5*usage.input {
		t.Fatalf("default estimate %d is below 125%% of recorded input %d", input, usage.input)
	}
	if input < usage.input {
		t.Fatalf("estimate %d does not cover recorded input %d", input, usage.input)
	}

	for _, limit := range limits {
		if limit < usage.output {
			continue
		}
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			req := req
			req.ID = "replay"
			req.MaxOutputTokens = limit
			cost, err := telemetry.CalculateCostMicroUSD(telemetry.TokenUsage{InputTokens: input, OutputTokens: limit}, prices[tier].Price())
			if err != nil {
				t.Fatal(err)
			}
			req.MaxCostMicroUSD = cost
			tokenCap := input + limit
			engine, err := NewRouter(Config{
				Tiers:            []TierConfig{prices[telemetry.TierFast], prices[telemetry.TierBalanced], prices[telemetry.TierFrontier]},
				Provider:         provider,
				AlwaysFrontier:   alwaysFrontier,
				PromptEstimators: overrides,
				Policy: BudgetPolicy{
					PerRequestMaxMicroUSD: cost, PerRunMaxMicroUSD: cost,
					PerRequestMaxTokens: tokenCap, PerRunMaxTokens: tokenCap,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			resp, rec, err := engine.Execute(context.Background(), req, nil)
			if err != nil || resp.Content != answer || resp.Tier != tier || !rec.Succeeded {
				t.Fatalf("Execute = %+v, %+v, %v", resp, rec, err)
			}
			if rec.InputTokens != usage.input || rec.CachedTokens != min(usage.input, usage.cached) || rec.OutputTokens != usage.output {
				t.Errorf("recorded usage = %+v, want %+v", rec, usage)
			}
			snap := engine.Snapshot()
			if snap.SettledCostMicroUSD > cost || snap.SettledTokens > tokenCap {
				t.Errorf("settled usage %+v exceeds cost cap %d or token cap %d", snap, cost, tokenCap)
			}
			assertSettled(t, engine)
		})
	}
}
