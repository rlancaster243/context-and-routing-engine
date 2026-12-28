package telemetry

import (
	"encoding/json"
	"math"
	"slices"
	"testing"
)

func TestWireFormat(t *testing.T) {
	if TierFast != "fast" || TierBalanced != "balanced" || TierFrontier != "frontier" {
		t.Fatal("unexpected tier constants")
	}
	cases := []struct {
		value any
		want  string
	}{
		{RoutingRecord{"sample", TierBalanced, []Tier{TierFast, TierBalanced}, 8, 3, 2, 7, 5, true, ""},
			`{"request_id":"sample","selected_tier":"balanced","fallback_chain":["fast","balanced"],"input_tokens":8,"cached_tokens":3,"output_tokens":2,"cost_micro_usd":7,"latency_ms":5,"succeeded":true,"failure_reason":""}`},
		{TokenUsage{8, 3, 2}, `{"input_tokens":8,"cached_tokens":3,"output_tokens":2}`},
		{TierPrice{1, 2, 3}, `{"input_micro_usd_per_million":1,"cached_input_micro_usd_per_million":2,"output_micro_usd_per_million":3}`},
	}
	for _, tc := range cases {
		got, err := json.Marshal(tc.value)
		if err != nil || string(got) != tc.want {
			t.Errorf("Marshal(%T) = %s, %v; want %s", tc.value, got, err, tc.want)
		}
	}
}

func TestEstimateTokens(t *testing.T) {
	for text, want := range map[string]int64{"": 0, "a": 1, "abc": 1, "abcd": 1, "abcde": 2, "é界": 2} {
		if got := EstimateTokens(text); got != want {
			t.Errorf("EstimateTokens(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestNearestRank(t *testing.T) {
	for _, tc := range []struct {
		values []int64
		p      int
		want   int64
		ok     bool
	}{
		{nil, 50, 0, false},
		{[]int64{7}, 95, 7, true},
		{[]int64{4, 1, 3, 2}, 50, 2, true},
		{[]int64{4, 1, 3, 2}, 95, 4, true},
		{[]int64{8, 3, 3}, 50, 3, true},
		{[]int64{1}, 90, 0, false},
	} {
		original := slices.Clone(tc.values)
		got, ok := NearestRank(tc.values, tc.p)
		if got != tc.want || ok != tc.ok || !slices.Equal(original, tc.values) {
			t.Errorf("NearestRank(%v, %d) = %d, %v; want %d, %v and unchanged input", original, tc.p, got, ok, tc.want, tc.ok)
		}
	}
}

func TestMoneyAndTokenHelpers(t *testing.T) {
	if MicroUSDPerUSD != 1_000_000 {
		t.Fatal("incorrect microdollar conversion")
	}
	check := func(label string, got int64, err error, want int64, wantErr error) {
		t.Helper()
		if got != want || err != wantErr {
			t.Errorf("%s = %d, %v; want %d, %v", label, got, err, want, wantErr)
		}
	}
	for _, tc := range []struct {
		a, b, want int64
		err        error
	}{
		{math.MaxInt64 - 1, 1, math.MaxInt64, nil},
		{-1, 0, 0, ErrInvalidInput},
		{0, -1, 0, ErrInvalidInput},
		{math.MaxInt64, 1, 0, ErrOverflow},
	} {
		got, err := AddMicroUSD(tc.a, tc.b)
		check("AddMicroUSD", got, err, tc.want, tc.err)
	}

	got, err := TotalTokens(TokenUsage{8, 3, 2})
	check("TotalTokens with cached input", got, err, 10, nil)
	got, err = TotalTokens(TokenUsage{math.MaxInt64, 0, 1})
	check("TotalTokens overflow", got, err, 0, ErrOverflow)
	for _, usage := range []TokenUsage{{-1, 0, 0}, {1, -1, 0}, {1, 0, -1}, {1, 2, 0}} {
		got, err := TotalTokens(usage)
		check("TotalTokens invalid usage", got, err, 0, ErrInvalidInput)
		got, err = CalculateCostMicroUSD(usage, TierPrice{})
		check("CalculateCostMicroUSD invalid usage", got, err, 0, ErrInvalidInput)
	}

	for _, tc := range []struct {
		usage TokenUsage
		price TierPrice
		want  int64
		err   error
	}{
		// The combined cost is 1.25. Rounding each component would give 3.
		{TokenUsage{2, 1, 1}, TierPrice{750_000, 250_000, 250_000}, 2, nil},
		{TokenUsage{2, 1, 1}, TierPrice{3_000_000, 1_000_000, 2_000_000}, 6, nil},
		{TokenUsage{}, TierPrice{}, 0, nil},
		{TokenUsage{}, TierPrice{-1, 0, 0}, 0, ErrInvalidInput},
		{TokenUsage{}, TierPrice{0, -1, 0}, 0, ErrInvalidInput},
		{TokenUsage{}, TierPrice{0, 0, -1}, 0, ErrInvalidInput},
		{TokenUsage{math.MaxInt64, 0, 0}, TierPrice{1_000_000, 0, 0}, math.MaxInt64, nil},
		{TokenUsage{math.MaxInt64, 0, 1}, TierPrice{1_000_000, 0, 1}, 0, ErrOverflow},
		{TokenUsage{math.MaxInt64, 0, 0}, TierPrice{math.MaxInt64, 0, 0}, 0, ErrOverflow},
	} {
		got, err := CalculateCostMicroUSD(tc.usage, tc.price)
		check("CalculateCostMicroUSD", got, err, tc.want, tc.err)
	}
}
