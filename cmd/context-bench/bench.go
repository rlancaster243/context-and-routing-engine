package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/rlancaster243/context-and-routing-engine/pkg/ctxengine"
	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// displayPath returns a path form safe for reports and messages: absolute
// paths are reduced to their base name, relative paths use forward slashes.
func displayPath(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Base(p)
	}
	return filepath.ToSlash(filepath.Clean(p))
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// pinnedSpec is the pinned prefix a session must preserve byte-identically.
type pinnedSpec struct {
	System      string
	Constraints []ctxengine.Constraint
	Goals       []string
	Invariants  []string
}

func (p pinnedSpec) texts() []string {
	out := make([]string, 0, len(p.Constraints)+len(p.Goals)+len(p.Invariants))
	for _, c := range p.Constraints {
		out = append(out, c.Text)
	}
	out = append(out, p.Goals...)
	out = append(out, p.Invariants...)
	return out
}

// checkPinned verifies that an assembled prompt still carries the system
// prompt, every pinned constraint, active goal, and open invariant
// byte-identically and in order at the head of the message list.
func checkPinned(p ctxengine.AssembledPrompt, spec pinnedSpec) []string {
	var problems []string
	if p.SystemPrompt != spec.System {
		problems = append(problems, "system prompt altered")
	}
	want := spec.texts()
	if len(p.Messages) < len(want) {
		return append(problems, fmt.Sprintf("pinned messages missing (%d of %d present)", len(p.Messages), len(want)))
	}
	for i, w := range want {
		m := p.Messages[i]
		if m.Role != "system" || m.Content != w {
			problems = append(problems, fmt.Sprintf("pinned item %d altered or dropped", i))
		}
	}
	return problems
}

type routingResult struct {
	Attempted     bool   `json:"attempted"`
	RequestID     string `json:"request_id"`
	SelectedTier  string `json:"selected_tier"`
	CostMicroUSD  int64  `json:"cost_micro_usd"`
	LatencyMs     int64  `json:"latency_ms"`
	Success       bool   `json:"success"`
	ExitCode      int    `json:"exit_code"`
	Classify      string `json:"classification"`
	FailureReason string `json:"failure_reason"`
}

type sessionReport struct {
	Fixture                    string        `json:"fixture"`
	SessionID                  string        `json:"session_id"`
	Status                     string        `json:"status"`
	Replayed                   bool          `json:"replayed"`
	Turns                      int           `json:"turns"`
	RawPeakTokens              int64         `json:"raw_peak_prompt_tokens"`
	RawCumulativeTokens        int64         `json:"raw_cumulative_prompt_tokens"`
	CompactedPeakTokens        int64         `json:"compacted_peak_prompt_tokens"`
	CompactedCumulativeTokens  int64         `json:"compacted_cumulative_prompt_tokens"`
	TokenReductionPct          float64       `json:"token_reduction_pct"`
	CompactionCount            int           `json:"compaction_count"`
	RawAvgPrefixCacheHit       float64       `json:"raw_avg_prefix_cache_hit_ratio"`
	CompactedAvgPrefixCacheHit float64       `json:"compacted_avg_prefix_cache_hit_ratio"`
	ConstraintChecks           int           `json:"constraint_checks"`
	ConstraintsRetainedChecks  int           `json:"constraint_checks_retained"`
	ConstraintRetentionPct     float64       `json:"constraint_retention_pct"`
	ArtifactsTotal             int           `json:"artifacts_total"`
	ArtifactsRetrieved         int           `json:"artifacts_retrieved"`
	ArtifactsLossless          bool          `json:"artifacts_lossless"`
	RepeatedOutputGroups       int           `json:"repeated_tool_output_groups"`
	CompactionLatencyP50Ms     *int64        `json:"compaction_latency_p50_ms"`
	CompactionLatencyP95Ms     *int64        `json:"compaction_latency_p95_ms"`
	Routing                    routingResult `json:"routing"`
	Violations                 []string      `json:"violations"`
	Errors                     []string      `json:"errors"`
	hitSumRaw, hitSumCompacted float64
	// Turn counts behind the averages, and the raw cumulative tokens over the
	// same turn prefix that the compacted replay completed. They differ from
	// Turns and RawCumulativeTokens only when a replay stops early.
	rawTurns, compactedTurns int
	rawComparableTokens      int64
	latencies                []int64
}

func (r *sessionReport) violate(format string, args ...any) {
	r.Violations = append(r.Violations, fmt.Sprintf(format, args...))
}

func (r *sessionReport) fail(format string, args ...any) {
	r.Errors = append(r.Errors, fmt.Sprintf(format, args...))
}

func (r *sessionReport) finish() {
	switch {
	case len(r.Errors) > 0:
		r.Status = "error"
	case len(r.Violations) > 0:
		r.Status = "violation"
	default:
		r.Status = "pass"
	}
}

// rawPolicy disables compaction: the high watermark can never be crossed.
var rawPolicy = ctxengine.CompactionPolicy{HighWatermarkTokens: math.MaxInt64, LowWatermarkTokens: 0, MinRecentTurns: 0}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// runSession replays one validated session raw and compacted.
func runSession(fixture string, s fixtureSession, seed int64, tiers []routing.TierConfig) sessionReport {
	rep := sessionReport{
		Fixture:    fixture,
		SessionID:  s.SessionID,
		Violations: []string{},
		Errors:     []string{},
	}
	replay(&rep, s, seed, tiers)
	rep.finish()
	return rep
}

func replay(rep *sessionReport, s fixtureSession, seed int64, tiers []routing.TierConfig) {
	if err := validateSession(s); err != nil {
		rep.fail("%v", err)
		return
	}
	if len(s.InvalidInput) > 0 && string(s.InvalidInput) != "null" {
		var ii fixtureInvalidInput
		if err := json.Unmarshal(s.InvalidInput, &ii); err != nil {
			rep.fail("%v: invalid_input object: %v", errInput, err)
			return
		}
		if ii.Target == "document" && !json.Valid([]byte(ii.Raw)) {
			rep.fail("%v: embedded document is malformed JSON", errInput)
			return
		}
	}
	spec := pinnedSpec{System: s.SystemPrompt, Constraints: s.constraints(), Goals: s.ActiveGoals, Invariants: s.OpenInvariants}
	rep.Turns = len(s.Turns)
	rawPerTurn := make([]int64, 0, len(s.Turns))

	// RAW baseline: compaction disabled.
	rawMgr, err := ctxengine.NewManager(ctxengine.ManagerConfig{
		SessionID: s.SessionID, Policy: rawPolicy, Seed: seed,
		ActiveGoals: s.ActiveGoals, OpenInvariants: s.OpenInvariants,
	})
	if err == nil {
		err = rawMgr.SetPinnedPrefix(s.SystemPrompt, spec.Constraints)
	}
	if err != nil {
		rep.fail("raw baseline: %v", err)
		return
	}
	for _, t := range s.Turns {
		if err := rawMgr.AppendTurnWithKind(t.Role, t.Content, t.Kind); err != nil {
			rep.fail("raw baseline append: %v", err)
			return
		}
		p, err := rawMgr.Assemble()
		if err != nil {
			rep.fail("raw baseline assemble: %v", err)
			return
		}
		rep.RawCumulativeTokens += p.EstimatedTokens
		rawPerTurn = append(rawPerTurn, p.EstimatedTokens)
		if p.EstimatedTokens > rep.RawPeakTokens {
			rep.RawPeakTokens = p.EstimatedTokens
		}
	}
	rawHistory := rawMgr.TurnHistory()
	rep.rawTurns = len(rawHistory)
	for _, tm := range rawHistory {
		rep.hitSumRaw += tm.PrefixCacheHitRatio
	}

	// COMPACTED run with the real session manager; Seed is always explicit.
	mgr, err := ctxengine.NewManager(ctxengine.ManagerConfig{
		SessionID: s.SessionID, Policy: s.policy(), Seed: seed,
		ActiveGoals: s.ActiveGoals, OpenInvariants: s.OpenInvariants,
	})
	if err == nil {
		err = mgr.SetPinnedPrefix(s.SystemPrompt, spec.Constraints)
	}
	if err != nil {
		rep.fail("compacted run: %v", err)
		return
	}

	var last ctxengine.AssembledPrompt
	completed := false
	mutated := false
	var evicted []string
	var refs []ctxengine.ArtifactRef
	for i, t := range s.Turns {
		if err := mgr.AppendTurnWithKind(t.Role, t.Content, t.Kind); err != nil {
			rep.fail("turn %d append: %v", i, err)
			break
		}
		p, err := mgr.Assemble()
		rep.ConstraintChecks++
		if err != nil {
			if errors.Is(err, ctxengine.ErrConstraintViolation) {
				rep.violate("turn %d: pinned constraint lost or altered: %v", i, err)
			} else {
				rep.fail("turn %d assemble: %v", i, err)
				// Assemble can return the prompt together with a compaction error
				// (for example a ledger failure). Account that turn so the metrics
				// cover every turn the manager recorded.
				if p.Messages != nil || p.SystemPrompt != "" || p.CompactionRecord != nil {
					accountTurn(rep, mgr, s, &mutated, &evicted, spec, p, i)
					refs = p.ArtifactRefs
				} else {
					rep.ConstraintChecks--
				}
			}
			break
		}
		accountTurn(rep, mgr, s, &mutated, &evicted, spec, p, i)
		refs = p.ArtifactRefs
		last = p
		completed = i == len(s.Turns)-1
	}
	compactedHistory := mgr.TurnHistory()
	if len(compactedHistory) < rep.compactedTurns {
		rep.compactedTurns = len(compactedHistory)
	}
	// Average only the turns that were accounted.
	compactedHistory = compactedHistory[:rep.compactedTurns]
	for _, tm := range compactedHistory {
		rep.hitSumCompacted += tm.PrefixCacheHitRatio
	}
	if rep.rawTurns > 0 {
		rep.RawAvgPrefixCacheHit = round6(rep.hitSumRaw / float64(rep.rawTurns))
	}
	if rep.compactedTurns > 0 {
		rep.CompactedAvgPrefixCacheHit = round6(rep.hitSumCompacted / float64(rep.compactedTurns))
	}
	// Compare the raw baseline over the same turn prefix the compacted replay
	// completed, so an early stop does not inflate the reduction.
	for i := 0; i < rep.compactedTurns && i < len(rawPerTurn); i++ {
		rep.rawComparableTokens += rawPerTurn[i]
	}
	if rep.ConstraintChecks > 0 {
		rep.ConstraintRetentionPct = round2(100 * float64(rep.ConstraintsRetainedChecks) / float64(rep.ConstraintChecks))
	}
	if rep.rawComparableTokens > 0 {
		rep.TokenReductionPct = round2(100 * float64(rep.rawComparableTokens-rep.CompactedCumulativeTokens) / float64(rep.rawComparableTokens))
	}
	if p50, ok := telemetry.NearestRank(rep.latencies, 50); ok {
		rep.CompactionLatencyP50Ms = &p50
	}
	if p95, ok := telemetry.NearestRank(rep.latencies, 95); ok {
		rep.CompactionLatencyP95Ms = &p95
	}
	rep.Replayed = true

	checkArtifacts(rep, s, mgr, refs, evicted)

	if len(rep.Errors) == 0 && completed {
		rep.Routing = routeSession(s, last, seed, tiers, rep)
	}
}

// accountTurn records one successfully assembled compacted turn: retention
// checks (including any simulated mutation), token totals, and the compaction
// record.
func accountTurn(rep *sessionReport, mgr *ctxengine.SessionManager, s fixtureSession, mutated *bool, evicted *[]string, spec pinnedSpec, p ctxengine.AssembledPrompt, i int) {
	// Simulated mutation: the engine's mutation hooks are unexported, so the
	// mutation is applied to a copy of the observed pinned messages right
	// after the first compaction and stays in effect for later turns.
	observed := p
	if s.Mutation != nil {
		if p.CompactionRecord != nil {
			*mutated = true
		}
		if *mutated {
			observed.Messages = s.Mutation.apply(s, p.Messages)
		}
	}
	problems := checkPinned(observed, spec)
	if *mutated {
		problems = append(problems, fmt.Sprintf("simulated mutation: %s constraint %s", s.Mutation.Action, s.Mutation.ConstraintID))
	}
	if vErr := mgr.VerifyConstraints(); vErr != nil {
		problems = append(problems, vErr.Error())
	}
	if len(problems) == 0 {
		rep.ConstraintsRetainedChecks++
	} else {
		rep.violate("turn %d: constraint retention failed: %s", i, strings.Join(problems, "; "))
	}
	rep.CompactedCumulativeTokens += p.EstimatedTokens
	rep.compactedTurns++
	if p.EstimatedTokens > rep.CompactedPeakTokens {
		rep.CompactedPeakTokens = p.EstimatedTokens
	}
	if rec := p.CompactionRecord; rec != nil {
		rep.CompactionCount++
		rep.latencies = append(rep.latencies, rec.CompactionLatencyMs)
		*evicted = append(*evicted, rec.EvictedRefIDs...)
		// The manager returns nil even when the pinned prefix alone is above
		// the low watermark, so TokensAfter is checked directly.
		if rec.TokensAfter > s.CompactionPolicy.LowWatermarkTokens {
			rep.violate("turn %d: compaction left %d tokens above low watermark %d", i, rec.TokensAfter, s.CompactionPolicy.LowWatermarkTokens)
		}
		if !rec.ConstraintsRetained {
			rep.violate("turn %d: compaction record reports constraints not retained", i)
		}
	}
}

// checkArtifacts retrieves every recorded artifact reference and verifies
// lossless content addressing.
func checkArtifacts(rep *sessionReport, s fixtureSession, mgr *ctxengine.SessionManager, refs []ctxengine.ArtifactRef, evicted []string) {
	known := map[string]ctxengine.ArtifactRef{}
	var ids []string
	add := func(id string) {
		if _, dup := known[id]; dup {
			return
		}
		known[id] = ctxengine.ArtifactRef{}
		ids = append(ids, id)
	}
	for _, r := range refs {
		add(r.RefID)
		known[r.RefID] = r
	}
	for _, id := range evicted {
		add(id)
	}
	originals := map[string]bool{}
	toolGroups := map[string]int{}
	var groupOrder []string
	for _, t := range s.Turns {
		h := sha256Hex(t.Content)
		originals[h] = true
		if t.Kind == ctxengine.ArtifactKindToolOutput {
			if toolGroups[h] == 0 {
				groupOrder = append(groupOrder, h)
			}
			toolGroups[h]++
		}
	}

	rep.ArtifactsTotal = len(ids)
	lossless := true
	for _, id := range ids {
		raw, err := mgr.Retrieve(id)
		if err != nil {
			rep.fail("artifact %s: retrieve failed: %v", id, err)
			lossless = false
			continue
		}
		h := sha256Hex(raw)
		ref := known[id]
		switch {
		case h[:16] != id:
			rep.fail("artifact %s: ref id is not the first 16 hex chars of the payload SHA-256", id)
			lossless = false
		case ref.SHA256 != "" && ref.SHA256 != h:
			rep.fail("artifact %s: payload SHA-256 does not match the recorded hash", id)
			lossless = false
		case !originals[h]:
			rep.fail("artifact %s: payload does not match any original turn", id)
			lossless = false
		default:
			rep.ArtifactsRetrieved++
		}
	}
	rep.ArtifactsLossless = lossless

	for _, h := range groupOrder {
		if toolGroups[h] < 2 {
			continue
		}
		rep.RepeatedOutputGroups++
		n := 0
		for _, r := range refs {
			if r.SHA256 == h {
				n++
				if r.RefID != h[:16] {
					rep.fail("repeated tool output %s: unexpected ref id %s", h[:16], r.RefID)
				}
			}
		}
		if n > 1 {
			rep.violate("repeated tool output %s produced %d distinct refs", h[:16], n)
		}
	}

	if len(s.MissingRefID) > 0 && string(s.MissingRefID) != "null" {
		var id string
		if err := json.Unmarshal(s.MissingRefID, &id); err != nil {
			rep.fail("%v: missing_ref_id must be a string", errInput)
		} else if _, err := mgr.Retrieve(id); err != nil {
			rep.fail("artifact %s: retrieve failed: %v", id, err)
		}
	}
}

// routeSession adapts the final compacted prompt and runs it through a real
// routing engine backed by a seeded mock provider.
func routeSession(s fixtureSession, p ctxengine.AssembledPrompt, seed int64, tiers []routing.TierConfig, rep *sessionReport) routingResult {
	res := routingResult{Attempted: true, RequestID: s.Routing.ID, FailureReason: "", Classify: "ok"}
	prov, err := routing.NewMockProvider(seed, tiers, nil)
	var eng *routing.Engine
	if err == nil {
		eng, err = routing.NewRouter(routing.Config{
			Tiers:    tiers,
			Provider: prov,
			Policy: routing.BudgetPolicy{
				PerRequestMaxMicroUSD: math.MaxInt64,
				PerRunMaxMicroUSD:     math.MaxInt64,
				PerRequestMaxTokens:   math.MaxInt64,
				PerRunMaxTokens:       math.MaxInt64,
			},
		})
	}
	if err != nil {
		res.ExitCode, res.Classify, res.FailureReason = 2, "error", err.Error()
		rep.fail("routing setup: %v", err)
		return res
	}
	_, rec, err := eng.Execute(context.Background(), toRoutingRequest(p, paramsOf(s.Routing)), nil)
	res.SelectedTier = string(rec.SelectedTier)
	res.CostMicroUSD = rec.CostMicroUSD
	res.LatencyMs = rec.LatencyMs
	res.Success = err == nil
	res.FailureReason = rec.FailureReason
	res.ExitCode = routing.ExitCode(err)
	switch res.ExitCode {
	case 0:
	case 1:
		res.Classify = "violation"
		rep.violate("routing: %v", err)
	default:
		res.Classify = "error"
		rep.fail("routing: %v", err)
	}
	return res
}
