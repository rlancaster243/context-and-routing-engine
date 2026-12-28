package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type totals struct {
	Sessions                   int     `json:"sessions"`
	Replayed                   int     `json:"sessions_replayed"`
	Turns                      int     `json:"turns"`
	RawPeakTokens              int64   `json:"raw_peak_prompt_tokens"`
	RawCumulativeTokens        int64   `json:"raw_cumulative_prompt_tokens"`
	CompactedPeakTokens        int64   `json:"compacted_peak_prompt_tokens"`
	CompactedCumulativeTokens  int64   `json:"compacted_cumulative_prompt_tokens"`
	TokenReductionPct          float64 `json:"token_reduction_pct"`
	CompactionCount            int     `json:"compaction_count"`
	RawAvgPrefixCacheHit       float64 `json:"raw_avg_prefix_cache_hit_ratio"`
	CompactedAvgPrefixCacheHit float64 `json:"compacted_avg_prefix_cache_hit_ratio"`
	ConstraintChecks           int     `json:"constraint_checks"`
	ConstraintsRetainedChecks  int     `json:"constraint_checks_retained"`
	ConstraintRetentionPct     float64 `json:"constraint_retention_pct"`
	ArtifactsTotal             int     `json:"artifacts_total"`
	ArtifactsRetrieved         int     `json:"artifacts_retrieved"`
	ArtifactsLossless          bool    `json:"artifacts_lossless"`
	CompactionLatencyP50Ms     *int64  `json:"compaction_latency_p50_ms"`
	CompactionLatencyP95Ms     *int64  `json:"compaction_latency_p95_ms"`
	Violations                 int     `json:"violations"`
	Errors                     int     `json:"errors"`
}

type report struct {
	Tool     string          `json:"tool"`
	Seed     int64           `json:"seed"`
	Fixtures []string        `json:"fixtures"`
	Tiers    string          `json:"tiers"`
	Verdict  string          `json:"verdict"`
	ExitCode int             `json:"exit_code"`
	Totals   totals          `json:"totals"`
	Sessions []sessionReport `json:"sessions"`
}

// buildReport aggregates session reports (already in input order) and
// decides the exit code: 2 wins over 1, which wins over 0.
func buildReport(seed int64, fixtures []string, tiers string, sessions []sessionReport) report {
	r := report{Tool: "context-bench", Seed: seed, Fixtures: fixtures, Tiers: tiers, Sessions: sessions}
	t := &r.Totals
	t.ArtifactsLossless = true
	var rawHit, compHit float64
	var rawTurns, compactedTurns int
	var rawComparable int64
	var lat []int64
	for _, s := range sessions {
		t.Sessions++
		t.Violations += len(s.Violations)
		t.Errors += len(s.Errors)
		if !s.Replayed {
			continue
		}
		t.Replayed++
		t.Turns += s.Turns
		t.RawCumulativeTokens += s.RawCumulativeTokens
		t.CompactedCumulativeTokens += s.CompactedCumulativeTokens
		t.RawPeakTokens = max(t.RawPeakTokens, s.RawPeakTokens)
		t.CompactedPeakTokens = max(t.CompactedPeakTokens, s.CompactedPeakTokens)
		t.CompactionCount += s.CompactionCount
		rawHit += s.hitSumRaw
		compHit += s.hitSumCompacted
		rawTurns += s.rawTurns
		compactedTurns += s.compactedTurns
		rawComparable += s.rawComparableTokens
		t.ConstraintChecks += s.ConstraintChecks
		t.ConstraintsRetainedChecks += s.ConstraintsRetainedChecks
		t.ArtifactsTotal += s.ArtifactsTotal
		t.ArtifactsRetrieved += s.ArtifactsRetrieved
		if !s.ArtifactsLossless {
			t.ArtifactsLossless = false
		}
		lat = append(lat, s.latencies...)
	}
	if rawTurns > 0 {
		t.RawAvgPrefixCacheHit = round6(rawHit / float64(rawTurns))
	}
	if compactedTurns > 0 {
		t.CompactedAvgPrefixCacheHit = round6(compHit / float64(compactedTurns))
	}
	if rawComparable > 0 {
		t.TokenReductionPct = round2(100 * float64(rawComparable-t.CompactedCumulativeTokens) / float64(rawComparable))
	}
	if t.ConstraintChecks > 0 {
		t.ConstraintRetentionPct = round2(100 * float64(t.ConstraintsRetainedChecks) / float64(t.ConstraintChecks))
	}
	if v, ok := telemetry.NearestRank(lat, 50); ok {
		t.CompactionLatencyP50Ms = &v
	}
	if v, ok := telemetry.NearestRank(lat, 95); ok {
		t.CompactionLatencyP95Ms = &v
	}
	switch {
	case t.Errors > 0:
		r.Verdict, r.ExitCode = "ERROR", 2
	case t.Violations > 0:
		r.Verdict, r.ExitCode = "VIOLATION", 1
	default:
		r.Verdict, r.ExitCode = "PASS", 0
	}
	return r
}

func renderJSON(r report) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func nullable(v *int64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%d", *v)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\n", " ").Replace(s)
}

func renderMarkdown(r report) []byte {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# Context Benchmark Report\n\n")
	w("- Seed: %d\n", r.Seed)
	w("- Fixtures: %s\n", strings.Join(r.Fixtures, ", "))
	w("- Tiers: %s\n", r.Tiers)
	w("- Verdict: %s (exit %d)\n\n", r.Verdict, r.ExitCode)

	t := r.Totals
	w("## Totals\n\n| Metric | Value |\n|---|---|\n")
	w("| Sessions (replayed) | %d (%d) |\n", t.Sessions, t.Replayed)
	w("| Turns | %d |\n", t.Turns)
	w("| Raw peak / cumulative prompt tokens | %d / %d |\n", t.RawPeakTokens, t.RawCumulativeTokens)
	w("| Compacted peak / cumulative prompt tokens | %d / %d |\n", t.CompactedPeakTokens, t.CompactedCumulativeTokens)
	w("| Token reduction | %.2f%% |\n", t.TokenReductionPct)
	w("| Compactions | %d |\n", t.CompactionCount)
	w("| Avg prefix-cache hit (raw / compacted) | %.6f / %.6f |\n", t.RawAvgPrefixCacheHit, t.CompactedAvgPrefixCacheHit)
	w("| Constraint retention | %.2f%% (%d/%d checks) |\n", t.ConstraintRetentionPct, t.ConstraintsRetainedChecks, t.ConstraintChecks)
	w("| Artifacts retrieved | %d/%d (lossless: %s) |\n", t.ArtifactsRetrieved, t.ArtifactsTotal, yesNo(t.ArtifactsLossless))
	w("| Compaction latency p50 / p95 (ms) | %s / %s |\n", nullable(t.CompactionLatencyP50Ms), nullable(t.CompactionLatencyP95Ms))
	w("| Violations / errors | %d / %d |\n\n", t.Violations, t.Errors)

	w("## Tokens by session\n\n")
	w("| Fixture | Session | Status | Turns | Raw peak | Raw cumulative | Compacted peak | Compacted cumulative | Reduction | Compactions | Raw cache hit | Compacted cache hit |\n")
	w("|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range r.Sessions {
		if !s.Replayed {
			w("| %s | %s | %s | n/a | n/a | n/a | n/a | n/a | n/a | n/a | n/a | n/a |\n", cell(s.Fixture), cell(s.SessionID), s.Status)
			continue
		}
		w("| %s | %s | %s | %d | %d | %d | %d | %d | %.2f%% | %d | %.6f | %.6f |\n",
			cell(s.Fixture), cell(s.SessionID), s.Status, s.Turns, s.RawPeakTokens, s.RawCumulativeTokens,
			s.CompactedPeakTokens, s.CompactedCumulativeTokens, s.TokenReductionPct, s.CompactionCount,
			s.RawAvgPrefixCacheHit, s.CompactedAvgPrefixCacheHit)
	}

	w("\n## Integrity and latency by session\n\n")
	w("| Session | Retention | Artifacts retrieved | Lossless | Repeated-output groups | Compaction p50 (ms) | Compaction p95 (ms) |\n")
	w("|---|---|---|---|---|---|---|\n")
	for _, s := range r.Sessions {
		if !s.Replayed {
			w("| %s | n/a | n/a | n/a | n/a | n/a | n/a |\n", cell(s.SessionID))
			continue
		}
		w("| %s | %.2f%% | %d/%d | %s | %d | %s | %s |\n", cell(s.SessionID), s.ConstraintRetentionPct,
			s.ArtifactsRetrieved, s.ArtifactsTotal, yesNo(s.ArtifactsLossless), s.RepeatedOutputGroups,
			nullable(s.CompactionLatencyP50Ms), nullable(s.CompactionLatencyP95Ms))
	}

	w("\n## Routing by session\n\n")
	w("| Session | Request | Tier | Cost (micro-USD) | Latency (ms) | Success | Exit | Classification | Failure reason |\n")
	w("|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range r.Sessions {
		rt := s.Routing
		if !rt.Attempted {
			w("| %s | n/a | n/a | n/a | n/a | n/a | n/a | not attempted | |\n", cell(s.SessionID))
			continue
		}
		tier := rt.SelectedTier
		if tier == "" {
			tier = "n/a"
		}
		w("| %s | %s | %s | %d | %d | %s | %d | %s | %s |\n", cell(s.SessionID), cell(rt.RequestID), tier,
			rt.CostMicroUSD, rt.LatencyMs, yesNo(rt.Success), rt.ExitCode, rt.Classify, cell(rt.FailureReason))
	}

	if t.Violations+t.Errors > 0 {
		w("\n## Findings\n\n")
		for _, s := range r.Sessions {
			for _, v := range s.Violations {
				w("- violation (exit 1) %s/%s: %s\n", cell(s.Fixture), cell(s.SessionID), cell(v))
			}
			for _, e := range s.Errors {
				w("- error (exit 2) %s/%s: %s\n", cell(s.Fixture), cell(s.SessionID), cell(e))
			}
		}
	}
	return []byte(b.String())
}
