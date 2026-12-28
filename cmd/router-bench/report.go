package main

import (
	"fmt"
	"io"

	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type benchmarkReport struct {
	Seed           int64            `json:"seed"`
	MinSuccessRate float64          `json:"min_success_rate"`
	ExitCode       int              `json:"exit_code"`
	Router         metrics          `json:"router"`
	Baseline       metrics          `json:"always_frontier"`
	Scenarios      []scenarioReport `json:"scenarios"`
}

type scenarioReport struct {
	ID       string       `json:"scenario_id"`
	ExitCode int          `json:"exit_code"`
	Error    string       `json:"error,omitempty"`
	Router   engineReport `json:"router"`
	Baseline engineReport `json:"always_frontier"`
}

type engineReport struct {
	ExitCode int             `json:"exit_code"`
	Error    string          `json:"error,omitempty"`
	Metrics  metrics         `json:"metrics"`
	Budget   *budgetSnapshot `json:"budget"`
	Requests []requestReport `json:"requests"`
}

type requestReport struct {
	telemetry.RoutingRecord
	ExitCode int `json:"exit_code"`
}

type metrics struct {
	RequestCount   int      `json:"request_count"`
	SuccessCount   int      `json:"success_count"`
	TotalCost      *int64   `json:"total_cost_micro_usd"`
	CostPerSuccess *int64   `json:"cost_per_successful_task_micro_usd"`
	SuccessRate    *float64 `json:"success_rate"`
	FallbackRate   *float64 `json:"fallback_rate"`
	P50            *int64   `json:"p50_latency_ms"`
	P95            *int64   `json:"p95_latency_ms"`
}

type budgetSnapshot struct {
	SettledCost    int64 `json:"settled_cost_micro_usd"`
	SettledTokens  int64 `json:"settled_tokens"`
	ReservedCost   int64 `json:"reserved_cost_micro_usd"`
	ReservedTokens int64 `json:"reserved_tokens"`
	Outstanding    int64 `json:"outstanding_reservations"`
	InputTokens    int64 `json:"settled_input_tokens"`
	CachedTokens   int64 `json:"settled_cached_tokens"`
	OutputTokens   int64 `json:"settled_output_tokens"`
}

func snapshot(b routing.BudgetSnapshot) *budgetSnapshot {
	return &budgetSnapshot{
		SettledCost: b.SettledCostMicroUSD, SettledTokens: b.SettledTokens,
		ReservedCost: b.ReservedCostMicroUSD, ReservedTokens: b.ReservedTokens,
		Outstanding: b.OutstandingReservations, InputTokens: b.SettledInputTokens,
		CachedTokens: b.SettledCachedTokens, OutputTokens: b.SettledOutputTokens,
	}
}

func summarize(records []requestReport) metrics {
	m := metrics{RequestCount: len(records)}
	var cost int64
	var costErr error
	var fallbacks int
	var latencies []int64
	for _, r := range records {
		if costErr == nil {
			cost, costErr = telemetry.AddMicroUSD(cost, r.CostMicroUSD)
		}
		if r.Succeeded {
			m.SuccessCount++
		}
		if len(r.FallbackChain) > 0 {
			fallbacks++
		}
		if r.SelectedTier != "" {
			latencies = append(latencies, r.LatencyMs)
		}
	}
	if costErr == nil {
		m.TotalCost = &cost
		if m.SuccessCount > 0 {
			count := int64(m.SuccessCount)
			perSuccess := cost / count
			if cost%count != 0 {
				perSuccess++
			}
			m.CostPerSuccess = &perSuccess
		}
	}
	if m.RequestCount > 0 {
		successRate := float64(m.SuccessCount) / float64(m.RequestCount)
		fallbackRate := float64(fallbacks) / float64(m.RequestCount)
		m.SuccessRate, m.FallbackRate = &successRate, &fallbackRate
	}
	if p50, ok := telemetry.NearestRank(latencies, 50); ok {
		m.P50 = &p50
	}
	if p95, ok := telemetry.NearestRank(latencies, 95); ok {
		m.P95 = &p95
	}
	return m
}

func metricExit(router, baseline metrics, stderr io.Writer) int {
	if router.TotalCost == nil || baseline.TotalCost == nil {
		fmt.Fprintln(stderr, "router-bench: aggregate cost exceeds int64 microUSD")
		return routing.ExitCode(routing.ErrOverflow)
	}
	return 0
}
