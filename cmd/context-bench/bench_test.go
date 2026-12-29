package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/ctxengine"
	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
)

func TestIntegrationBenchmarkSeed42(t *testing.T) {
	code, md, js := runToFiles(t, t.TempDir(),
		"--seed", "42", "--fixtures", absPath(t, benchFixture), "--tiers", absPath(t, tiersFixture))
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, md)
	}
	r := decodeReport(t, js)
	if r.Seed != 42 || r.Verdict != "PASS" || r.ExitCode != 0 {
		t.Fatalf("unexpected header: %+v", r)
	}
	if got := len(r.Sessions); got != 4 {
		t.Fatalf("sessions = %d, want 4", got)
	}
	tot := r.Totals
	if tot.ConstraintRetentionPct != 100 || tot.ConstraintChecks == 0 || tot.ConstraintChecks != tot.ConstraintsRetainedChecks {
		t.Errorf("retention not 100%%: %+v", tot)
	}
	if !tot.ArtifactsLossless || tot.ArtifactsRetrieved != tot.ArtifactsTotal || tot.ArtifactsTotal == 0 {
		t.Errorf("artifacts not lossless: %d/%d", tot.ArtifactsRetrieved, tot.ArtifactsTotal)
	}
	if tot.CompactionCount < 4 {
		t.Errorf("compactions = %d, want >= 4", tot.CompactionCount)
	}
	if tot.CompactedCumulativeTokens >= tot.RawCumulativeTokens || tot.TokenReductionPct <= 0 {
		t.Errorf("no token reduction: raw %d compacted %d", tot.RawCumulativeTokens, tot.CompactedCumulativeTokens)
	}
	if tot.CompactionLatencyP50Ms == nil || tot.CompactionLatencyP95Ms == nil {
		t.Errorf("latency percentiles missing")
	}
	wantOrder := []string{"session-001", "session-002", "session-003", "session-004"}
	for i, s := range r.Sessions {
		if s.SessionID != wantOrder[i] {
			t.Errorf("session %d = %s, want %s (input order)", i, s.SessionID, wantOrder[i])
		}
		if s.Status != "pass" || s.ConstraintRetentionPct != 100 || !s.ArtifactsLossless {
			t.Errorf("%s: %+v", s.SessionID, s)
		}
		if !s.Routing.Attempted || !s.Routing.Success || s.Routing.ExitCode != 0 || s.Routing.SelectedTier == "" || s.Routing.CostMicroUSD <= 0 || s.Routing.LatencyMs <= 0 {
			t.Errorf("%s routing: %+v", s.SessionID, s.Routing)
		}
	}
	// session-004 never crosses the high watermark: null percentiles.
	if s4 := findSession(t, r, "session-004"); s4.CompactionLatencyP50Ms != nil || s4.CompactionCount != 0 {
		t.Errorf("session-004 should have no compactions: %+v", s4)
	}
	if !strings.Contains(string(js), `"compaction_latency_p50_ms": null`) || !bytes.Contains(md, []byte("n/a")) {
		t.Errorf("empty percentile samples must be null in JSON and n/a in Markdown")
	}
	// Repeated identical tool output yields one stable ref in session-001.
	if s1 := findSession(t, r, "session-001"); s1.RepeatedOutputGroups < 1 {
		t.Errorf("session-001 repeated output group not detected")
	}
	// Reports must not record absolute paths.
	for _, b := range [][]byte{md, js} {
		if bytes.Contains(b, []byte(absPath(t, "../.."))) || bytes.Contains(b, []byte(os.TempDir())) {
			t.Errorf("report contains an absolute path")
		}
	}
}

func TestDefaultFixturePathsResolveFromWorkingDirectory(t *testing.T) {
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir("../.."); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI(t)
	if code != 0 || !strings.Contains(out, "Verdict: PASS") {
		t.Fatalf("default run: code %d stderr %q", code, errs)
	}
}

func TestStdoutFormats(t *testing.T) {
	code, out, _ := runCLI(t, "-fixtures", benchFixture, "-tiers", tiersFixture, "-format", "json")
	if code != 0 || !strings.HasPrefix(out, "{\n") {
		t.Fatalf("json stdout: code %d", code)
	}
	code, out, _ = runCLI(t, "-fixtures", benchFixture, "-tiers", tiersFixture)
	if code != 0 || !strings.HasPrefix(out, "# Context Benchmark Report") {
		t.Fatalf("md stdout: code %d", code)
	}
}

func TestAdapterMapping(t *testing.T) {
	p := ctxengine.AssembledPrompt{
		SystemPrompt: "sys prompt",
		Messages: []ctxengine.Message{
			{Role: "system", Content: "pinned"},
			{Role: "user", Content: "hello"},
			{Role: "tool", Content: ""},
		},
		EstimatedTokens: 99,
	}
	rp := routingParams{ID: "req-1", Difficulty: "high", Risk: "medium", MaxCostMicroUSD: 1234, MaxOutputTokens: 77}
	got := toRoutingRequest(p, rp)
	if got.ID != "req-1" || got.SystemPrefix != "sys prompt" ||
		got.Difficulty != routing.DifficultyHigh || got.Risk != routing.RiskMedium ||
		got.MaxCostMicroUSD != 1234 || got.MaxOutputTokens != 77 {
		t.Fatalf("scalar fields not mapped: %+v", got)
	}
	if len(got.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(got.Messages))
	}
	for i, m := range p.Messages {
		if got.Messages[i].Role != m.Role || got.Messages[i].Content != m.Content {
			t.Errorf("message %d mapped wrong: %+v", i, got.Messages[i])
		}
	}
	// The adapter must not alias the source slice.
	got.Messages[0].Content = "changed"
	if p.Messages[0].Content != "pinned" {
		t.Errorf("adapter aliased ctxengine messages")
	}
	empty := toRoutingRequest(ctxengine.AssembledPrompt{}, rp)
	if empty.SystemPrefix != "" || len(empty.Messages) != 0 {
		t.Errorf("empty prompt mapped wrong: %+v", empty)
	}
}

// TestAdapterRealEngines wires a real manager into a real routing engine and
// checks the two packages agree on the prompt size.
func TestAdapterRealEngines(t *testing.T) {
	doc, _, err := loadFixtures(benchFixture)
	if err != nil {
		t.Fatal(err)
	}
	s := doc.Sessions[0]
	m, err := ctxengine.NewManager(ctxengine.ManagerConfig{
		SessionID: s.SessionID, Policy: s.policy(), Seed: 42,
		ActiveGoals: s.ActiveGoals, OpenInvariants: s.OpenInvariants,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetPinnedPrefix(s.SystemPrompt, s.constraints()); err != nil {
		t.Fatal(err)
	}
	var last ctxengine.AssembledPrompt
	for _, tr := range s.Turns {
		if err := m.AppendTurnWithKind(tr.Role, tr.Content, tr.Kind); err != nil {
			t.Fatal(err)
		}
		if last, err = m.Assemble(); err != nil {
			t.Fatal(err)
		}
	}
	req := toRoutingRequest(last, paramsOf(s.Routing))
	n, err := routing.PromptTokens(req)
	if err != nil || n != last.EstimatedTokens {
		t.Fatalf("routing prompt tokens %d (err %v) != ctxengine estimate %d", n, err, last.EstimatedTokens)
	}
	rep := &sessionReport{}
	tiers, _, err := loadTiers(tiersFixture)
	if err != nil {
		t.Fatal(err)
	}
	res := routeSession(s, last, 42, tiers, rep)
	if !res.Success || res.SelectedTier != "balanced" || res.ExitCode != 0 || len(rep.Violations)+len(rep.Errors) != 0 {
		t.Fatalf("routing result: %+v %+v", res, rep)
	}
}

func TestDeterminism(t *testing.T) {
	args := []string{"--seed", "42", "--fixtures", benchFixture, "--tiers", tiersFixture}
	c1, md1, js1 := runToFiles(t, t.TempDir(), args...)
	c2, md2, js2 := runToFiles(t, t.TempDir(), args...)
	if c1 != 0 || c2 != 0 {
		t.Fatalf("exit codes %d %d", c1, c2)
	}
	if !bytes.Equal(md1, md2) {
		t.Errorf("markdown differs between runs")
	}
	if !bytes.Equal(js1, js2) {
		t.Errorf("json differs between runs")
	}
	// Including edge and invalid sets with failures stays deterministic.
	more := append(append([]string{}, args...), "--edge-fixtures", edgeFixture, "--invalid-fixtures", invalidFixture)
	_, mdA, jsA := runToFiles(t, t.TempDir(), more...)
	_, mdB, jsB := runToFiles(t, t.TempDir(), more...)
	if !bytes.Equal(mdA, mdB) || !bytes.Equal(jsA, jsB) {
		t.Errorf("reports with failures differ between runs")
	}
}

func TestOtherSeedsWork(t *testing.T) {
	for _, seed := range []string{"0", "7", "-3"} {
		code, md, js := runToFiles(t, t.TempDir(), "--seed", seed, "--fixtures", benchFixture, "--tiers", tiersFixture)
		if code != 0 {
			t.Fatalf("seed %s: exit %d", seed, code)
		}
		r := decodeReport(t, js)
		if r.Seed == 0 && seed != "0" || !strings.Contains(string(md), "Seed: "+seed) {
			t.Errorf("seed %s not recorded", seed)
		}
	}
}

// TestSeedReachesManager guards the explicit Seed carry-forward: seed 0 must
// be honoured verbatim by the manager rather than silently replaced.
func TestSeedReachesManager(t *testing.T) {
	doc, _, err := loadFixtures(benchFixture)
	if err != nil {
		t.Fatal(err)
	}
	tiers, _, err := loadTiers(tiersFixture)
	if err != nil {
		t.Fatal(err)
	}
	s := doc.Sessions[2] // session-003 compacts once
	first := map[int64]int64{}
	for _, seed := range []int64{0, 1, 42, -5} {
		rep := runSession("benchmark.json", s, seed, tiers)
		if len(rep.latencies) == 0 {
			t.Fatal("expected a compaction")
		}
		first[seed] = rep.latencies[0]
		m, _ := ctxengine.NewManager(ctxengine.ManagerConfig{SessionID: s.SessionID, Policy: s.policy(), Seed: seed,
			ActiveGoals: s.ActiveGoals, OpenInvariants: s.OpenInvariants})
		_ = m.SetPinnedPrefix(s.SystemPrompt, s.constraints())
		var rec *ctxengine.CompactionRecord
		for _, tr := range s.Turns {
			_ = m.AppendTurnWithKind(tr.Role, tr.Content, tr.Kind)
			p, _ := m.Assemble()
			if p.CompactionRecord != nil {
				rec = p.CompactionRecord
			}
		}
		want := ctxengine.CompactionLatencyMs(seed, rec.SessionID, rec.TurnIndex, rec.TokensBefore)
		if rep.latencies[0] != want {
			t.Errorf("seed %d: latency %d, want %d", seed, rep.latencies[0], want)
		}
	}
	if first[0] == first[42] {
		t.Errorf("seeds 0 and 42 both yield latency %d; test cannot distinguish them", first[0])
	}
}

func TestMutationEdgeSessions(t *testing.T) {
	code, _, js := runToFiles(t, t.TempDir(), "--fixtures", edgeFixture, "--tiers", tiersFixture)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	r := decodeReport(t, js)
	for id, action := range map[string]string{"edge-retention-drop": "drop", "edge-retention-alter": "alter"} {
		s := findSession(t, r, id)
		if s.Status != "violation" || len(s.Errors) != 0 {
			t.Fatalf("%s: status %s errors %v", id, s.Status, s.Errors)
		}
		if s.CompactionCount < 1 || s.ConstraintRetentionPct >= 100 || s.ConstraintsRetainedChecks >= s.ConstraintChecks {
			t.Errorf("%s: compactions %d retention %.2f", id, s.CompactionCount, s.ConstraintRetentionPct)
		}
		found := false
		for _, v := range s.Violations {
			if strings.Contains(v, "simulated mutation: "+action) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no violation names the mutation: %v", id, s.Violations)
		}
	}
}

func TestMutationCombinedInvalidExitsTwo(t *testing.T) {
	code, _, js := runToFiles(t, t.TempDir(), "--fixtures", invalidFixture, "--tiers", tiersFixture)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	s := findSession(t, decodeReport(t, js), "invalid-combined-lost-constraint-corrupt-artifact")
	if s.Status != "error" || len(s.Errors) == 0 {
		t.Fatalf("status %s errors %v", s.Status, s.Errors)
	}
}

func TestMutationInvalidInput(t *testing.T) {
	good := sessionJSON("s1", 400, 200, 1, 1000000, 8)
	for name, mut := range map[string]string{
		"unknown action":     `{"constraint_id":"INV-01","action":"shuffle","replacement_text":""}`,
		"unknown constraint": `{"constraint_id":"INV-99","action":"drop","replacement_text":""}`,
	} {
		bad := strings.Replace(good, `"mutation":null`, `"mutation":`+mut, 1)
		code, _, _ := runCLI(t, "--fixtures", writeSessionsFixture(t, bad), "--tiers", tiersFixture)
		if code != 2 {
			t.Errorf("%s: exit = %d, want 2", name, code)
		}
	}
}

func TestExitCodeZero(t *testing.T) {
	code, _, _ := runCLI(t, "--fixtures", benchFixture, "--tiers", tiersFixture, "--md", filepath.Join(t.TempDir(), "o.md"))
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
}

func TestExitCodeOneEdgeCases(t *testing.T) {
	code, _, js := runToFiles(t, t.TempDir(), "--fixtures", edgeFixture, "--tiers", tiersFixture)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	r := decodeReport(t, js)
	if r.Verdict != "VIOLATION" || r.Totals.Errors != 0 {
		t.Fatalf("verdict %s errors %d", r.Verdict, r.Totals.Errors)
	}

	limit := findSession(t, r, "edge-routing-limit")
	if limit.Status != "violation" || limit.Routing.ExitCode != 1 || limit.Routing.FailureReason != "ErrBudgetExceeded" || limit.Routing.Success {
		t.Errorf("edge-routing-limit: %+v", limit.Routing)
	}

	// The manager returns a nil error here; only TokensAfter reveals the miss.
	over := findSession(t, r, "edge-pinned-over-low")
	if over.Status != "violation" || len(over.Errors) != 0 || over.ConstraintRetentionPct != 100 {
		t.Fatalf("edge-pinned-over-low: %+v", over)
	}
	if !strings.Contains(strings.Join(over.Violations, "\n"), "above low watermark 150") {
		t.Errorf("missing low-watermark violation: %v", over.Violations)
	}

	for _, id := range []string{"edge-watermark-boundary", "edge-watermark-equal", "edge-watermark-below", "edge-encoding"} {
		if s := findSession(t, r, id); s.Status != "pass" {
			t.Errorf("%s status %s: %v", id, s.Status, s.Violations)
		}
	}
	if eq := findSession(t, r, "edge-watermark-equal"); eq.CompactionCount != 0 {
		t.Errorf("equality must not compact")
	}
	if b := findSession(t, r, "edge-watermark-boundary"); b.CompactionCount != 1 {
		t.Errorf("boundary compactions = %d, want 1", b.CompactionCount)
	}
}

func TestExitCodeOneTempFixtures(t *testing.T) {
	// Routing budget only.
	p := writeSessionsFixture(t, sessionJSON("tight-budget", 100000, 50000, 1, 1, 4))
	if code, _, _ := runCLI(t, "--fixtures", p, "--tiers", tiersFixture, "--format", "json"); code != 1 {
		t.Errorf("budget: exit %d, want 1", code)
	}
	// Pinned prefix above the low watermark but compaction triggered.
	p = writeSessionsFixture(t, sessionJSON("low-miss", 120, 5, 1, 100000, 6))
	code, _, js := runToFiles(t, t.TempDir(), "--fixtures", p, "--tiers", tiersFixture)
	if code != 1 {
		t.Fatalf("low-miss: exit %d, want 1", code)
	}
	s := findSession(t, decodeReport(t, js), "low-miss")
	if s.CompactionCount == 0 || !strings.Contains(strings.Join(s.Violations, ";"), "low watermark") {
		t.Errorf("low-miss: %+v", s)
	}
}

func TestExitCodeTwoInvalidFixtures(t *testing.T) {
	code, _, js := runToFiles(t, t.TempDir(), "--fixtures", invalidFixture, "--tiers", tiersFixture)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	r := decodeReport(t, js)
	if r.Verdict != "ERROR" || len(r.Sessions) != 9 {
		t.Fatalf("verdict %s sessions %d", r.Verdict, len(r.Sessions))
	}
	for _, s := range r.Sessions {
		if s.Status != "error" || len(s.Errors) == 0 {
			t.Errorf("%s: status %s, want error", s.SessionID, s.Status)
		}
	}
	// The combined case loses a constraint (1) and has a missing artifact (2): 2 wins.
	if c := findSession(t, r, "invalid-combined-lost-constraint-corrupt-artifact"); !strings.Contains(strings.Join(c.Errors, ";"), "corrupt") {
		t.Errorf("combined case should report a corrupt artifact: %v", c.Errors)
	}
}

func TestExitCodeTwoUsageAndIO(t *testing.T) {
	dir := t.TempDir()
	malformed := filepath.Join(dir, "bad.json")
	unknownField := filepath.Join(dir, "unknown.json")
	trailing := filepath.Join(dir, "trailing.json")
	empty := filepath.Join(dir, "empty.json")
	for p, c := range map[string]string{
		malformed:    `{"seed": 42, "sessions": [`,
		unknownField: `{"seed":42,"synthetic":true,"sessions":[],"surprise":1}`,
		trailing:     `{"seed":42,"synthetic":true,"sessions":[]} {}`,
		empty:        `{"seed":42,"synthetic":true,"sessions":[]}`,
	} {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	unknownSessionField := writeSessionsFixture(t, strings.Replace(sessionJSON("x", 100, 50, 1, 100, 2), `"mutation":null`, `"bogus":true`, 1))
	unknownTurnField := writeSessionsFixture(t, strings.Replace(sessionJSON("x", 100, 50, 1, 100, 2), `"kind":"tool_output"`, `"kind":"tool_output","extra":1`, 1))
	badRole := writeSessionsFixture(t, strings.Replace(sessionJSON("x", 100, 50, 1, 100, 2), `"Role":"user"`, `"Role":"robot"`, 1))
	badKind := writeSessionsFixture(t, strings.Replace(sessionJSON("x", 100, 50, 1, 100, 2), `"kind":"turn"`, `"kind":"blob"`, 1))
	badDiff := writeSessionsFixture(t, strings.Replace(sessionJSON("x", 100000, 5000, 1, 100, 2), `"Difficulty":"medium"`, `"Difficulty":"extreme"`, 1))
	badTiers := filepath.Join(dir, "tiers.json")
	if err := os.WriteFile(badTiers, []byte(`{"tiers": []}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]string{
		"unknown flag":          {"--no-such-flag"},
		"bad seed":              {"--seed", "abc"},
		"bad format":            {"--format", "xml", "--fixtures", benchFixture},
		"stray argument":        {"extra", "--fixtures", benchFixture},
		"missing fixtures":      {"--fixtures", filepath.Join(dir, "nope.json")},
		"missing edge fixtures": {"--fixtures", benchFixture, "--edge-fixtures", filepath.Join(dir, "nope.json")},
		"malformed json":        {"--fixtures", malformed},
		"unknown field":         {"--fixtures", unknownField},
		"trailing data":         {"--fixtures", trailing},
		"no sessions":           {"--fixtures", empty},
		"unknown session field": {"--fixtures", unknownSessionField},
		"unknown turn field":    {"--fixtures", unknownTurnField},
		"unknown role":          {"--fixtures", badRole},
		"unknown kind":          {"--fixtures", badKind},
		"unknown difficulty":    {"--fixtures", badDiff},
		"missing tiers":         {"--fixtures", benchFixture, "--tiers", filepath.Join(dir, "nope.json")},
		"invalid tiers":         {"--fixtures", benchFixture, "--tiers", badTiers},
		"unwritable md":         {"--fixtures", benchFixture, "--tiers", tiersFixture, "--md", filepath.Join(dir, "missing-dir", "r.md")},
		"unwritable json":       {"--fixtures", benchFixture, "--tiers", tiersFixture, "--json", filepath.Join(dir, "missing-dir", "r.json")},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runCLI(t, args...)
			if code != 2 {
				t.Fatalf("exit = %d, want 2 (stderr %q)", code, stderr)
			}
			if stderr == "" {
				t.Errorf("expected an error message on stderr")
			}
			if strings.Contains(stderr, dir) {
				t.Errorf("stderr leaks an absolute path: %q", stderr)
			}
		})
	}
}

func TestExitTwoWinsOverOne(t *testing.T) {
	// A budget violation (1) and an invalid-input session (2) in one run.
	code, _, js := runToFiles(t, t.TempDir(),
		"--fixtures", edgeFixture, "--invalid-fixtures", invalidFixture, "--tiers", tiersFixture)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	r := decodeReport(t, js)
	if r.Totals.Violations == 0 || r.Totals.Errors == 0 || r.Verdict != "ERROR" {
		t.Fatalf("both classes must be tracked: %+v", r.Totals)
	}
	if got := findSession(t, r, "edge-routing-limit").Status; got != "violation" {
		t.Errorf("all sessions are evaluated: edge-routing-limit = %s", got)
	}

	// A violation plus an unwritable output path also yields 2.
	p := writeSessionsFixture(t, sessionJSON("tight-budget", 100000, 50000, 1, 1, 4))
	bad := filepath.Join(t.TempDir(), "missing-dir", "r.md")
	if code, _, _ := runCLI(t, "--fixtures", p, "--tiers", tiersFixture, "--md", bad); code != 2 {
		t.Errorf("violation + unwritable output: exit %d, want 2", code)
	}

	// Valid sessions around an invalid one in the same file: error wins and
	// the neighbours still run in input order.
	mixed := writeSessionsFixture(t,
		sessionJSON("a-budget", 100000, 50000, 1, 1, 4),
		strings.Replace(sessionJSON("b-bad", 100000, 50000, 1, 100, 2), `"kind":"turn"`, `"kind":"blob"`, 1),
		sessionJSON("c-ok", 100000, 50000, 1, 100000, 2))
	code, _, js = runToFiles(t, t.TempDir(), "--fixtures", mixed, "--tiers", tiersFixture)
	r = decodeReport(t, js)
	if code != 2 || r.Sessions[0].Status != "violation" || r.Sessions[1].Status != "error" || r.Sessions[2].Status != "pass" {
		t.Errorf("mixed run: code %d statuses %s %s %s", code, r.Sessions[0].Status, r.Sessions[1].Status, r.Sessions[2].Status)
	}
}

func TestHelp(t *testing.T) {
	for _, flagName := range []string{"-h", "--help", "-help"} {
		code, out, errs := runCLI(t, flagName)
		if code != 0 || !strings.Contains(out, "Usage:") || !strings.Contains(out, "--seed") || errs != "" {
			t.Errorf("%s: code %d stdout %q stderr %q", flagName, code, out, errs)
		}
	}
}

func TestSingleAndDoubleDashFlags(t *testing.T) {
	a := []string{"-seed", "9", "-fixtures", benchFixture, "-tiers", tiersFixture, "-format", "json"}
	b := []string{"--seed=9", "--fixtures=" + benchFixture, "--tiers=" + tiersFixture, "--format=json"}
	_, outA, _ := runCLI(t, a...)
	_, outB, _ := runCLI(t, b...)
	if outA == "" || outA != outB {
		t.Errorf("single- and double-dash forms must behave identically")
	}
}

func TestNoWriteIntoTestdata(t *testing.T) {
	before, _ := os.ReadFile(benchFixture)
	runToFiles(t, t.TempDir(), "--fixtures", benchFixture, "--tiers", tiersFixture)
	after, _ := os.ReadFile(benchFixture)
	if !bytes.Equal(before, after) {
		t.Fatal("fixture modified")
	}
}

// ---- checker unit tests ----

func spec() pinnedSpec {
	return pinnedSpec{
		System:      "sys",
		Constraints: []ctxengine.Constraint{{ID: "A", Text: "c1"}, {ID: "B", Text: "c2"}},
		Goals:       []string{"g1"},
		Invariants:  []string{"i1"},
	}
}

func goodPrompt() ctxengine.AssembledPrompt {
	return ctxengine.AssembledPrompt{
		SystemPrompt: "sys",
		Messages: []ctxengine.Message{
			{Role: "system", Content: "c1"}, {Role: "system", Content: "c2"},
			{Role: "system", Content: "g1"}, {Role: "system", Content: "i1"},
			{Role: "user", Content: "hi"},
		},
	}
}

func TestCheckPinned(t *testing.T) {
	if got := checkPinned(goodPrompt(), spec()); len(got) != 0 {
		t.Fatalf("intact prompt flagged: %v", got)
	}
	mut := map[string]func(p *ctxengine.AssembledPrompt){
		"system altered":     func(p *ctxengine.AssembledPrompt) { p.SystemPrompt = "sys " },
		"constraint dropped": func(p *ctxengine.AssembledPrompt) { p.Messages = append(p.Messages[:1:1], p.Messages[2:]...) },
		"constraint altered": func(p *ctxengine.AssembledPrompt) { p.Messages[1].Content = "c2 " },
		"goal altered":       func(p *ctxengine.AssembledPrompt) { p.Messages[2].Content = "G1" },
		"invariant dropped":  func(p *ctxengine.AssembledPrompt) { p.Messages = p.Messages[:3] },
		"reordered":          func(p *ctxengine.AssembledPrompt) { p.Messages[0], p.Messages[1] = p.Messages[1], p.Messages[0] },
		"role changed":       func(p *ctxengine.AssembledPrompt) { p.Messages[0].Role = "user" },
		"all messages gone":  func(p *ctxengine.AssembledPrompt) { p.Messages = nil },
	}
	for name, f := range mut {
		t.Run(name, func(t *testing.T) {
			p := goodPrompt()
			p.Messages = append([]ctxengine.Message(nil), p.Messages...)
			f(&p)
			if got := checkPinned(p, spec()); len(got) == 0 {
				t.Fatalf("mutation not detected")
			}
		})
	}
}

func TestBuildReportRetentionFailureIsExitOne(t *testing.T) {
	s := sessionReport{Replayed: true, Turns: 2, ConstraintChecks: 2, ConstraintsRetainedChecks: 1, Violations: []string{"x"}, Errors: []string{}}
	r := buildReport(42, []string{"f.json"}, "t.json", []sessionReport{s})
	if r.ExitCode != 1 || r.Totals.ConstraintRetentionPct != 50 {
		t.Fatalf("got exit %d retention %v", r.ExitCode, r.Totals.ConstraintRetentionPct)
	}
	s.Errors = []string{"e"}
	if r = buildReport(42, nil, "t.json", []sessionReport{s}); r.ExitCode != 2 {
		t.Fatalf("exit 2 must win, got %d", r.ExitCode)
	}
}

// corruptingStore returns altered bytes on Get to model a lossy store.
type corruptingStore struct{ *ctxengine.MemoryArtifactStore }

func (c corruptingStore) Get(id string) (string, error) {
	raw, err := c.MemoryArtifactStore.Get(id)
	return raw + "!", err
}

type missingStore struct{ *ctxengine.MemoryArtifactStore }

func (missingStore) Get(string) (string, error) { return "", ctxengine.ErrArtifactCorrupt }

func compactedManager(t *testing.T, store ctxengine.ArtifactStore) (*ctxengine.SessionManager, fixtureSession, []ctxengine.ArtifactRef, []string) {
	t.Helper()
	doc, err := parseFixtures([]byte(`{"seed":42,"synthetic":true,"sessions":[`+sessionJSON("unit", 150, 100, 1, 1000, 8)+`]}`), "unit")
	if err != nil {
		t.Fatal(err)
	}
	s := doc.Sessions[0]
	m, err := ctxengine.NewManager(ctxengine.ManagerConfig{SessionID: s.SessionID, Policy: s.policy(), Seed: 42, Store: store,
		ActiveGoals: s.ActiveGoals, OpenInvariants: s.OpenInvariants})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.SetPinnedPrefix(s.SystemPrompt, s.constraints())
	var refs []ctxengine.ArtifactRef
	var evicted []string
	for _, tr := range s.Turns {
		_ = m.AppendTurnWithKind(tr.Role, tr.Content, tr.Kind)
		p, err := m.Assemble()
		if err != nil {
			t.Fatal(err)
		}
		refs = p.ArtifactRefs
		if p.CompactionRecord != nil {
			evicted = append(evicted, p.CompactionRecord.EvictedRefIDs...)
		}
	}
	if len(refs) == 0 {
		t.Fatal("expected artifact refs")
	}
	return m, s, refs, evicted
}

func TestCheckArtifacts(t *testing.T) {
	t.Run("lossless", func(t *testing.T) {
		m, s, refs, ev := compactedManager(t, nil)
		var rep sessionReport
		checkArtifacts(&rep, s, m, refs, ev)
		if !rep.ArtifactsLossless || rep.ArtifactsRetrieved != rep.ArtifactsTotal || rep.ArtifactsTotal == 0 || len(rep.Violations)+len(rep.Errors) != 0 {
			t.Fatalf("%+v", rep)
		}
	})
	t.Run("altered bytes are a corrupt-artifact error", func(t *testing.T) {
		store := corruptingStore{ctxengine.NewArtifactStore()}
		m, s, refs, ev := compactedManager(t, store)
		var rep sessionReport
		checkArtifacts(&rep, s, m, refs, ev)
		if rep.ArtifactsLossless || rep.ArtifactsRetrieved != 0 || len(rep.Errors) == 0 || len(rep.Violations) != 0 {
			t.Fatalf("%+v", rep)
		}
	})
	t.Run("retrieval failure is an input/io error", func(t *testing.T) {
		store := missingStore{ctxengine.NewArtifactStore()}
		m, s, refs, ev := compactedManager(t, store)
		var rep sessionReport
		checkArtifacts(&rep, s, m, refs, ev)
		if rep.ArtifactsLossless || len(rep.Errors) == 0 {
			t.Fatalf("%+v", rep)
		}
		if !errors.Is(ctxengine.ErrArtifactCorrupt, ctxengine.ErrArtifactCorrupt) {
			t.Fatal("sanity")
		}
	})
	t.Run("unknown ref id", func(t *testing.T) {
		m, s, refs, ev := compactedManager(t, nil)
		var rep sessionReport
		checkArtifacts(&rep, s, m, refs, append(ev, "0123456789abcdef"))
		if rep.ArtifactsLossless || len(rep.Errors) == 0 {
			t.Fatalf("%+v", rep)
		}
	})
}

func TestDisplayPathHidesAbsolutePaths(t *testing.T) {
	if got := displayPath(absPath(t, benchFixture)); got != "benchmark.json" {
		t.Errorf("abs: %q", got)
	}
	if got := displayPath("testdata/ctxengine/benchmark.json"); got != "testdata/ctxengine/benchmark.json" {
		t.Errorf("rel: %q", got)
	}
}
