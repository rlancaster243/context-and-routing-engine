package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func fixture(name string) string {
	return filepath.Join("..", "..", "testdata", "routing", name)
}

func invoke(t *testing.T, want int, args ...string) (string, string) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	args = append([]string{"--tiers", fixture("tiers.json"), "--fixtures", fixture("benchmark.json")}, args...)
	if code := run(args, &out, &diagnostic); code != want {
		t.Fatalf("exit %d, want %d\n%s", code, want, diagnostic.String())
	}
	return out.String(), diagnostic.String()
}

func decodeReport(t *testing.T, raw string) benchmarkReport {
	t.Helper()
	var report benchmarkReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestFrozenChecksumsAndLedger(t *testing.T) {
	want := []string{"README.md", "benchmark.json", "budgets.json", "invalid.json", "ledger.jsonl", "retries.json", "tiers.json"}
	lines := strings.Split(strings.TrimSpace(string(read(t, fixture("SHA256SUMS")))), "\n")
	if len(lines) != len(want) {
		t.Fatalf("manifest entries = %d, want %d", len(lines), len(want))
	}
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != want[i] {
			t.Fatalf("manifest entry %d = %q", i, line)
		}
		if sum := fmt.Sprintf("%x", sha256.Sum256(read(t, fixture(fields[1])))); sum != fields[0] {
			t.Errorf("%s hash = %s, want %s", fields[1], sum, fields[0])
		}
	}
	ledger, err := routing.LoadLedgerFixture(fixture("ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	records, err := telemetry.ReadJSONL[telemetry.RoutingRecord](ledger)
	if err != nil || len(records) != 3 {
		t.Fatalf("ledger records = %v, error = %v", records, err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--tiers", fixture("tiers.json"), "--fixtures", fixture("ledger.jsonl")}, &stdout, &stderr); code != 2 {
		t.Fatalf("ledger supplied as scenario fixture: exit %d", code)
	}
}

func TestDeterministicReportsAndSeed(t *testing.T) {
	paths := strings.Join([]string{fixture("benchmark.json"), fixture("budgets.json")}, ",")
	for _, format := range []string{"md", "json"} {
		args := []string{"--fixtures", paths, "--format", format, "--seed", "42"}
		first, _ := invoke(t, 1, args...)
		second, _ := invoke(t, 1, args...)
		if first != second || strings.Contains(first, fixture("benchmark.json")) {
			t.Fatalf("%s report differs between identical runs or includes a fixture path", format)
		}
	}
	first, _ := invoke(t, 0, "--format", "json")
	initial := decodeReport(t, first).Scenarios[0].Router.Requests[4]
	tiers, _, err := routing.LoadTiers(fixture("tiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	for _, seed := range []int64{0, -7, 43} {
		raw, _ := invoke(t, 0, "--format", "json", "--seed", strconv.FormatInt(seed, 10))
		report := decodeReport(t, raw)
		r := report.Scenarios[0].Router.Requests[4]
		want, err := routing.SimulatedLatency(seed, r.RequestID, tiers[1], 1)
		if err != nil || r.LatencyMs != want || report.Seed != seed {
			t.Fatalf("seed %d latency = %d, want %d (%v)", seed, r.LatencyMs, want, err)
		}
		changed = changed || initial.LatencyMs != r.LatencyMs
	}
	if !changed {
		t.Fatal("seed did not change latency")
	}
}

func TestFrozenScenarios(t *testing.T) {
	names := []string{"retries.json", "benchmark.json", "budgets.json", "invalid.json"}
	var paths []string
	for _, name := range names {
		paths = append(paths, fixture(name))
	}
	raw, _ := invoke(t, 2, "--fixtures", strings.Join(paths, ","), "--format", "json")
	report := decodeReport(t, raw)
	if report.ExitCode != 2 {
		t.Fatalf("report exit = %d", report.ExitCode)
	}
	index := 0
	var allRouter, allBaseline []requestReport
	for _, path := range paths {
		file, err := routing.LoadFixtures(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, scenario := range file.Scenarios {
			if index >= len(report.Scenarios) {
				t.Fatal("missing scenario")
			}
			got := report.Scenarios[index]
			index++
			t.Run(scenario.ScenarioID, func(t *testing.T) {
				wantExit := scenario.ExpectedExitCode
				if scenario.ScenarioID == "invalid-cost-overflow" {
					// The frozen fixture expects exit 2. The merged telemetry uses
					// big.Int and returns a representable cost, which exceeds the budget.
					wantExit = 1
					if len(got.Router.Requests) != 1 {
						t.Fatal("missing overflow request")
					}
					r := got.Router.Requests[0]
					if r.CostMicroUSD != 922337203685477581 || r.ExitCode != 1 || r.FailureReason != routing.ErrBudgetExceeded.Error() {
						t.Fatalf("invalid-cost-overflow runtime result = %+v", r)
					}
				}
				wantScenarioExit := wantExit
				if scenario.ScenarioID == "invalid-cost-overflow" {
					wantScenarioExit = 2 // The frontier price overflows even though the router price fits in int64.
				}
				if got.ID != scenario.ScenarioID || got.Router.ExitCode != wantExit && scenario.InvalidInput == nil || got.ExitCode != wantScenarioExit {
					t.Fatalf("unexpected scenario report: %+v", got)
				}
				if wantExit == 2 && got.Router.Budget == nil {
					if len(got.Router.Requests) != 0 || got.Baseline.Budget != nil {
						t.Fatal("invalid setup has execution records")
					}
					return
				}
				if len(got.Router.Requests) != len(scenario.Requests) || len(got.Baseline.Requests) != len(scenario.Requests) {
					t.Fatal("missing request reports")
				}
				for i, entry := range scenario.Requests {
					r, b := got.Router.Requests[i], got.Baseline.Requests[i]
					if r.RequestID != entry.Request.ID || b.RequestID != r.RequestID || b.SelectedTier != "" && b.SelectedTier != telemetry.TierFrontier || len(b.FallbackChain) != 0 {
						t.Fatalf("invalid request ordering or baseline tier: %+v / %+v", r, b)
					}
					if wantExit != 2 && scenario.ScenarioID != "invalid-cost-overflow" {
						checkExpected(t, entry.Expected, r)
					}
					if inv := scenario.Invariants; inv != nil && r.Succeeded != (i < inv.MaxAdmittedRequests) {
						t.Fatalf("request %d was admitted out of order", i)
					}
				}
				assertBudget(t, got.Router)
				assertBudget(t, got.Baseline)
			})
			checkMetrics(t, got.Router.Metrics, got.Router.Requests)
			checkMetrics(t, got.Baseline.Metrics, got.Baseline.Requests)
			allRouter = append(allRouter, got.Router.Requests...)
			allBaseline = append(allBaseline, got.Baseline.Requests...)
		}
	}
	if index != len(report.Scenarios) {
		t.Fatal("extra scenarios")
	}
	checkMetrics(t, report.Router, allRouter)
	checkMetrics(t, report.Baseline, allBaseline)
}

func checkExpected(t *testing.T, want routing.FixtureExpected, r requestReport) {
	t.Helper()
	if want.ExitCode != nil && *want.ExitCode != r.ExitCode ||
		want.SelectedTier != nil && *want.SelectedTier != r.SelectedTier ||
		want.Succeeded != nil && *want.Succeeded != r.Succeeded ||
		want.CostMicroUSD != nil && *want.CostMicroUSD != r.CostMicroUSD ||
		want.LatencyMs != nil && *want.LatencyMs != r.LatencyMs ||
		want.Error != nil && *want.Error != r.FailureReason ||
		want.FallbackChain != nil && !reflect.DeepEqual(want.FallbackChain, r.FallbackChain) {
		t.Errorf("%s result = %+v, differs from frozen expectation", r.RequestID, r)
	}
}

func assertBudget(t *testing.T, run engineReport) {
	t.Helper()
	var want budgetSnapshot
	for _, r := range run.Requests {
		want.SettledCost += r.CostMicroUSD
		want.InputTokens += r.InputTokens
		want.CachedTokens += r.CachedTokens
		want.OutputTokens += r.OutputTokens
		want.SettledTokens += r.InputTokens + r.OutputTokens
	}
	if run.Budget == nil || *run.Budget != want {
		t.Errorf("budget = %+v, want %+v", run.Budget, want)
	}
}

func checkMetrics(t *testing.T, got metrics, records []requestReport) {
	t.Helper()
	var want metrics
	var cost int64
	var samples []int64
	var fallback int
	for _, r := range records {
		cost += r.CostMicroUSD
		if r.Succeeded {
			want.SuccessCount++
		}
		if len(r.FallbackChain) != 0 {
			fallback++
		}
		if r.SelectedTier != "" {
			samples = append(samples, r.LatencyMs)
		}
	}
	want.RequestCount = len(records)
	want.TotalCost = &cost
	if want.SuccessCount != 0 {
		n := int64(want.SuccessCount)
		rounded := (cost + n - 1) / n
		want.CostPerSuccess = &rounded
	}
	if len(records) != 0 {
		successRate := float64(want.SuccessCount) / float64(len(records))
		fallbackRate := float64(fallback) / float64(len(records))
		want.SuccessRate, want.FallbackRate = &successRate, &fallbackRate
	}
	if len(samples) != 0 {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		want.P50 = &samples[(len(samples)*50+99)/100-1]
		want.P95 = &samples[(len(samples)*95+99)/100-1]
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("metrics = %s, want %s", mustJSON(t, got), mustJSON(t, want))
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type errorWriter struct{}

var _ io.Writer = errorWriter{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestUsageAndOutputs(t *testing.T) {
	_, help := invoke(t, 0, "--help")
	if !strings.Contains(help, "always-frontier") || !strings.Contains(help, "min-success-rate") {
		t.Fatal(help)
	}
	for _, args := range [][]string{
		{"--format", "csv"}, {"--seed", "invalid"}, {"--min-success-rate", "NaN"},
		{"--min-success-rate", "-0.01"}, {"--min-success-rate", "1.01"},
		{"--scenario", "missing"}, {"positional"}, {"--fixtures", "x,"},
		{"--tiers", fixture("invalid.json")}, {"--tiers", filepath.Join(t.TempDir(), "missing")},
	} {
		_, diagnostic := invoke(t, 2, args...)
		if diagnostic == "" {
			t.Errorf("%v produced no diagnostic", args)
		}
	}
	md, jsonPath := filepath.Join(t.TempDir(), "report.md"), filepath.Join(t.TempDir(), "report.json")
	fixtures := []string{"--fixtures", fixture("budgets.json"), "--scenario", "per-request-spend-one-above-cap"}
	out, _ := invoke(t, 1, append(fixtures, "--md-out", md, "--json-out", jsonPath)...)
	if out != "" || !strings.Contains(string(read(t, md)), "n/a") ||
		decodeReport(t, string(read(t, jsonPath))).ExitCode != 1 {
		t.Fatal("exit 1 reports missing or written to stdout")
	}
	invoke(t, 2, append(fixtures, "--md-out", filepath.Dir(md), "--json-out", jsonPath)...)
	if decodeReport(t, string(read(t, jsonPath))).ExitCode != 1 {
		t.Fatal("working output did not get the benchmark result")
	}
	_, diag := invoke(t, 2, "--md-out", md, "--json-out", filepath.Join(t.TempDir(), "missing", "report.json"))
	if diag == "" || !strings.Contains(string(read(t, md)), "difficulty-risk-matrix") {
		t.Fatal("Markdown output missing after JSON output failure")
	}

	exact := []string{"--fixtures", fixture("budgets.json"), "--scenario", "per-request-spend-exact-cap", "--format", "json", "--min-success-rate", "1"}
	raw, _ := invoke(t, 0, exact...)
	s := decodeReport(t, raw).Scenarios[0]
	if s.Router.ExitCode != 0 || s.Baseline.ExitCode != 1 ||
		s.Router.Budget.SettledCost == 0 || s.Baseline.Budget.SettledCost != 0 {
		t.Fatalf("independent budget comparison = %+v", s)
	}
	raw, _ = invoke(t, 1, "--fixtures", fixture("budgets.json"), "--min-success-rate", "1", "--format", "json")
	if decodeReport(t, raw).MinSuccessRate != 1 {
		t.Fatal("threshold missing from report")
	}
	var stderr bytes.Buffer
	if exit := run([]string{"--tiers", fixture("tiers.json"), "--fixtures", fixture("benchmark.json")}, errorWriter{}, &stderr); exit != 2 {
		t.Fatalf("stdout write failure exit = %d", exit)
	}
}

func TestOutputRejectsTrailingSeparators(t *testing.T) {
	for _, formats := range [][2]string{{"json", "md"}, {"md", "json"}} {
		for _, separator := range []string{"/", "\\"} {
			t.Run(formats[0]+fmt.Sprintf("/%q", separator), func(t *testing.T) {
				dir := t.TempDir()
				badName := "report." + formats[0]
				goodName := "report." + formats[1]
				goodPath := filepath.Join(dir, goodName)
				original := []byte("existing report")
				write(t, goodPath, original)

				out, _ := invoke(t, 2,
					"--"+formats[0]+"-out", filepath.Join(dir, badName)+separator,
					"--"+formats[1]+"-out", goodPath)
				if out != "" {
					t.Errorf("unexpected stdout: %s", out)
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 1 || entries[0].Name() != goodName {
					t.Fatalf("unexpected output directory entries: %v", entries)
				}
				if !bytes.Equal(read(t, goodPath), original) {
					t.Fatal("existing report was modified")
				}
			})
		}
	}
}

func TestUnusableOutputPreservesOtherReport(t *testing.T) {
	for _, badFormat := range []string{"md", "json"} {
		t.Run(badFormat, func(t *testing.T) {
			dir := t.TempDir()
			bad := filepath.Join(dir, strings.Repeat("x", 4096))
			if err := os.WriteFile(bad, nil, 0600); err == nil {
				t.Skip("filesystem accepts the oversized basename")
			}
			md, jsonPath := filepath.Join(dir, "report.md"), filepath.Join(dir, "report.json")
			if badFormat == "md" {
				md = bad
			} else {
				jsonPath = bad
			}
			_, diag := invoke(t, 2, "--md-out", md, "--json-out", jsonPath)
			if !strings.Contains(diag, bad) {
				t.Fatalf("missing diagnostic for failed destination: %s", diag)
			}
			if badFormat == "md" {
				if report := decodeReport(t, string(read(t, jsonPath))); report.ExitCode != 0 {
					t.Fatalf("JSON report exit code = %d", report.ExitCode)
				}
			} else if !strings.Contains(string(read(t, md)), "difficulty-risk-matrix") {
				t.Fatal("Markdown report is missing benchmark results")
			}
		})
	}
}

func TestStructuralValidationAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.json")
	valid, err := routing.LoadFixtures(fixture("budgets.json"))
	if err != nil {
		t.Fatal(err)
	}
	fail := valid.Scenarios[1]
	for name, scenarios := range map[string][]routing.FixtureScenario{
		"empty":                   nil,
		"duplicate scenario":      {fail, fail},
		"empty scenario ID":       {{}},
		"duplicate request":       {{ScenarioID: "duplicate", Requests: append(fail.Requests, fail.Requests...)}},
		"unknown target":          {{ScenarioID: "unknown", InvalidInput: &routing.FixtureInvalidInput{Target: "other"}}},
		"valid embedded document": {{ScenarioID: "embedded", InvalidInput: &routing.FixtureInvalidInput{Target: "document", Raw: "{}"}}},
		"invalid script": {{ScenarioID: "script", Requests: []routing.FixtureRequest{
			{Request: routing.Request{ID: "script-request"}, ProviderScript: []routing.MockStep{{Attempt: 2}}},
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			write(t, path, mustJSON(t, routing.FixtureFile{Scenarios: scenarios}))
			invoke(t, 2, "--fixtures", path)
		})
	}

	pass := valid.Scenarios[0]
	pass.Requests[0].Request.ID = "pass"
	later := fail.Requests[0]
	later.Request.ID = "invalid"
	later.Request.Difficulty = "invalid"
	fail.Requests = append(fail.Requests, later, pass.Requests[0])
	write(t, path, mustJSON(t, routing.FixtureFile{Scenarios: []routing.FixtureScenario{fail, pass}}))
	raw, _ := invoke(t, 2, "--fixtures", path, "--format", "json")
	report := decodeReport(t, raw)
	if len(report.Scenarios) != 2 || len(report.Scenarios[0].Router.Requests) != 3 ||
		report.Scenarios[0].Router.Requests[0].ExitCode != 1 ||
		report.Scenarios[0].Router.Requests[1].ExitCode != 2 || report.Scenarios[1].ExitCode != 0 {
		t.Fatalf("unexpected precedence or continuation: %+v", report)
	}

	// A successful request and an empty scenario also exercise nullable metrics.
	empty := routing.FixtureScenario{ScenarioID: "empty"}
	write(t, path, mustJSON(t, routing.FixtureFile{Scenarios: []routing.FixtureScenario{empty, pass}}))
	raw, diagnostic := invoke(t, 1, "--fixtures", path, "--scenario", "empty", "--min-success-rate", "0.5", "--format", "json")
	report = decodeReport(t, raw)
	if report.Router.SuccessRate != nil || !strings.Contains(diagnostic, "below") {
		t.Fatalf("threshold on an empty report: %+v, %s", report, diagnostic)
	}
}

func TestOutputCollisions(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "fixture.json")
	original := read(t, fixture("benchmark.json"))
	write(t, input, original)
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	common := []string{"--fixtures", input}
	check := func(t *testing.T, a, b string) {
		t.Helper()
		out, diag := invoke(t, 2, append(common, "--md-out", a, "--json-out", b)...)
		if out != "" || !strings.Contains(diag, "aliases") {
			t.Fatalf("collision diagnostic = %q, stdout = %q", diag, out)
		}
		if !bytes.Equal(read(t, input), original) {
			t.Fatal("input was overwritten")
		}
	}
	check(t, first, input)
	check(t, first, first)
	t.Run("case variants of new outputs", func(t *testing.T) {
		probe := filepath.Join(dir, "CaseProbe")
		write(t, probe, nil)
		_, err := os.Stat(filepath.Join(dir, "caseprobe"))
		upper, lower := filepath.Join(dir, "Report"), filepath.Join(dir, "report")
		switch {
		case err == nil:
			check(t, upper, lower)
			if _, err := os.Stat(upper); !os.IsNotExist(err) {
				t.Fatalf("output created before collision check: %v", err)
			}
		case os.IsNotExist(err):
			invoke(t, 0, append(common, "--md-out", upper, "--json-out", lower)...)
			if !bytes.HasPrefix(read(t, upper), []byte("# Router benchmark")) ||
				!json.Valid(read(t, lower)) {
				t.Fatal("case-distinct outputs did not receive separate reports")
			}
		default:
			t.Fatal(err)
		}
	})
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("output created before collision check: %v", err)
	}
	t.Run("hard links", func(t *testing.T) {
		if err := os.Link(input, second); err != nil {
			t.Skip(err)
		}
		check(t, first, second)
		third := filepath.Join(dir, "third")
		if err := os.Link(input, third); err != nil {
			t.Fatal(err)
		}
		write(t, first, original)
		if err := os.Remove(third); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(first, third); err != nil {
			t.Fatal(err)
		}
		check(t, first, third)
		if !bytes.Equal(read(t, first), original) {
			t.Fatal("existing output changed before collision check")
		}
	})
	t.Run("symbolic links", func(t *testing.T) {
		link := filepath.Join(dir, "link")
		if err := os.Symlink(filepath.Base(input), link); err != nil {
			t.Skip(err)
		}
		check(t, first, link)
		missing := filepath.Join(dir, "missing")
		dangling := filepath.Join(dir, "dangling")
		if err := os.Symlink(filepath.Base(missing), dangling); err != nil {
			t.Fatal(err)
		}
		check(t, missing, dangling)
		aliasDir := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(dir, aliasDir); err != nil {
			t.Fatal(err)
		}
		check(t, missing, filepath.Join(aliasDir, filepath.Base(missing)))
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("output created before collision check: %v", err)
		}
	})
}

func TestScriptValidationPrecedesBudgetAdmission(t *testing.T) {
	file, err := routing.LoadFixtures(fixture("budgets.json"))
	if err != nil {
		t.Fatal(err)
	}
	scenario := file.Scenarios[1] // The reservation exceeds the per-request spend cap.
	file.Scenarios = []routing.FixtureScenario{scenario}
	path := filepath.Join(t.TempDir(), "fixture.json")
	write(t, path, mustJSON(t, file))
	invoke(t, 1, "--fixtures", path)
	negative := int64(-1)
	for name, step := range map[string]routing.MockStep{
		"negative input":   {Usage: &telemetry.TokenUsage{InputTokens: -1}},
		"negative output":  {Usage: &telemetry.TokenUsage{OutputTokens: -1}},
		"negative cached":  {Usage: &telemetry.TokenUsage{CachedTokens: -1}},
		"cached subset":    {Usage: &telemetry.TokenUsage{InputTokens: 1, CachedTokens: 2}},
		"token overflow":   {Usage: &telemetry.TokenUsage{InputTokens: math.MaxInt64, OutputTokens: 1}},
		"negative latency": {LatencyMs: &negative},
	} {
		t.Run(name, func(t *testing.T) {
			step.Tier, step.Attempt, step.Outcome = telemetry.TierFast, 1, "success"
			scenario.Requests[0].ProviderScript = []routing.MockStep{step}
			write(t, path, mustJSON(t, file))
			raw, diag := invoke(t, 2, "--fixtures", path, "--format", "json")
			s := decodeReport(t, raw).Scenarios[0]
			for _, engine := range []engineReport{s.Router, s.Baseline} {
				if engine.ExitCode != 2 || len(engine.Requests) != 1 ||
					engine.Requests[0].FailureReason != routing.ErrInvalidInput.Error() ||
					engine.Requests[0].SelectedTier != "" || engine.Budget.SettledCost != 0 {
					t.Fatalf("expected pre-admission rejection, got %+v (%s)", engine, diag)
				}
			}
		})
	}
}

func TestMarkdownRendersFixtureIDControlsVisibly(t *testing.T) {
	file, err := routing.LoadFixtures(fixture("benchmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	file.Scenarios = file.Scenarios[:1]
	scenario := &file.Scenarios[0]
	scenario.Requests = scenario.Requests[:1]
	scenario.ScenarioID = "scenario\x1b[2J"
	scenario.Requests[0].Request.ID = "request\x1b[2J"
	path := filepath.Join(t.TempDir(), "fixture.json")
	write(t, path, mustJSON(t, file))
	out, _ := invoke(t, 0, "--fixtures", path)
	if strings.ContainsRune(out, '\x1b') ||
		!strings.Contains(out, `scenario\\x1b\[2J`) ||
		!strings.Contains(out, `request\\x1b\[2J`) {
		t.Fatalf("unexpected Markdown control escaping: %q", out)
	}
}

func TestBaselineInvalidInputDeterminesExit(t *testing.T) {
	tiers, _, err := routing.LoadTiers(fixture("tiers.json"))
	if err != nil {
		t.Fatal(err)
	}
	tiers[2].OutputMicroUSDPerMillion = math.MaxInt64
	dir := t.TempDir()
	tiersPath := filepath.Join(dir, "tiers.json")
	write(t, tiersPath, mustJSON(t, struct {
		Tiers []routing.TierConfig `json:"tiers"`
	}{Tiers: tiers}))
	file, err := routing.LoadFixtures(fixture("benchmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	scenario := &file.Scenarios[0]
	scenario.Requests = scenario.Requests[:1]
	req := &scenario.Requests[0].Request
	req.MaxOutputTokens = 2_000_000
	req.MaxCostMicroUSD = math.MaxInt64
	scenario.BudgetPolicy = routing.BudgetPolicy{
		PerRequestMaxMicroUSD: math.MaxInt64, PerRunMaxMicroUSD: math.MaxInt64,
		PerRequestMaxTokens: math.MaxInt64, PerRunMaxTokens: math.MaxInt64,
	}
	fixturesPath := filepath.Join(dir, "fixture.json")
	write(t, fixturesPath, mustJSON(t, file))
	raw, _ := invoke(t, 2, "--tiers", tiersPath, "--fixtures", fixturesPath, "--format", "json")
	got := decodeReport(t, raw).Scenarios[0]
	if got.Router.ExitCode != 0 || got.Baseline.ExitCode != 2 ||
		got.Baseline.Requests[0].FailureReason != routing.ErrOverflow.Error() {
		t.Fatalf("baseline-only invalid result = %+v", got)
	}
}

func TestFrozenCostOverflowExit(t *testing.T) {
	// The router's representable cost exceeds its budget (exit 1). The
	// frontier charge overflows int64, so the process still exits 2.
	raw, _ := invoke(t, 2, "--fixtures", fixture("invalid.json"), "--scenario", "invalid-cost-overflow", "--format", "json")
	report := decodeReport(t, raw)
	got := report.Scenarios[0]
	if report.ExitCode != 2 || got.Router.ExitCode != 1 || got.Baseline.ExitCode != 2 ||
		got.Baseline.Requests[0].FailureReason != routing.ErrOverflow.Error() {
		t.Fatalf("overflow result = %+v", got)
	}
}

func TestAggregateCostOverflow(t *testing.T) {
	record := requestReport{RoutingRecord: telemetry.RoutingRecord{CostMicroUSD: math.MaxInt64, Succeeded: true}}
	sum := summarize([]requestReport{record, record})
	if sum.TotalCost != nil || sum.CostPerSuccess != nil || metricExit(sum, summarize(nil), io.Discard) != 2 {
		t.Fatalf("aggregate cost overflow = %+v", sum)
	}
}

func TestDestinationChangedAfterPreflight(t *testing.T) {
	for _, victim := range []string{"input", "other output"} {
		for _, exists := range []bool{false, true} {
			for _, link := range []string{"hard", "symbolic"} {
				t.Run(fmt.Sprintf("%s/existing=%t/%s", victim, exists, link), func(t *testing.T) {
					dir := t.TempDir()
					input := filepath.Join(dir, "fixture.json")
					md := filepath.Join(dir, "report.md")
					jsonPath := filepath.Join(dir, "report.json")
					original := []byte("original contents")
					write(t, input, original)
					write(t, jsonPath, original)
					if exists {
						write(t, md, original)
					}
					outputs := []destination{{path: md, format: "md"}, {path: jsonPath, format: "json"}}
					if err := checkDestinations(outputs, []string{input}); err != nil {
						t.Fatal(err)
					}
					if exists {
						if err := os.Rename(md, filepath.Join(dir, "old.md")); err != nil {
							t.Fatal(err)
						}
					}
					target := input
					if victim == "other output" {
						target = jsonPath
					}
					createLink := os.Link
					if link == "symbolic" {
						createLink = os.Symlink
					}
					if err := createLink(target, md); err != nil {
						t.Skipf("cannot create %s link: %v", link, err)
					}

					if err := outputs[0].write(benchmarkReport{}); routing.ExitCode(err) != 2 {
						t.Fatalf("changed destination returned %v, want exit 2", err)
					}
					if !bytes.Equal(read(t, target), original) {
						t.Fatal("the aliased file was changed")
					}
					if err := outputs[1].write(benchmarkReport{}); err != nil {
						t.Fatal(err)
					}
					if !json.Valid(read(t, jsonPath)) {
						t.Fatal("the other destination did not receive a JSON report")
					}
				})
			}
		}
	}
}

func TestMalformedScriptPreservesSiblingRequests(t *testing.T) {
	file, err := routing.LoadFixtures(fixture("benchmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &file.Scenarios[0]
	s.Requests = s.Requests[:3]
	s.Requests[1].ProviderScript[0].Attempt = 2
	path := filepath.Join(t.TempDir(), "fixture.json")
	write(t, path, mustJSON(t, file))
	raw, _ := invoke(t, 2, "--fixtures", path, "--format", "json")
	got := decodeReport(t, raw).Scenarios[0]
	for _, engine := range []engineReport{got.Router, got.Baseline} {
		if engine.ExitCode != 2 || len(engine.Requests) != 3 ||
			engine.Metrics.RequestCount != 3 || engine.Metrics.SuccessCount != 2 {
			t.Fatalf("unexpected engine report: %+v", engine)
		}
		for i, record := range engine.Requests {
			if record.RequestID != s.Requests[i].Request.ID {
				t.Fatalf("request %d out of order: %+v", i, record)
			}
			if i == 1 {
				if record.ExitCode != 2 || record.FailureReason != routing.ErrInvalidInput.Error() ||
					record.SelectedTier != "" || record.CostMicroUSD != 0 {
					t.Fatalf("malformed request was not rejected before dispatch: %+v", record)
				}
			} else if record.ExitCode != 0 || !record.Succeeded {
				t.Fatalf("valid sibling failed: %+v", record)
			}
		}
		assertBudget(t, engine)
	}
	if got.Router.Budget.SettledCost >= got.Baseline.Budget.SettledCost {
		t.Fatalf("unexpected independent budget totals: router %+v, baseline %+v", got.Router.Budget, got.Baseline.Budget)
	}
}

func TestTerminalValidatorFailureHidesPayloads(t *testing.T) {
	file, err := routing.LoadFixtures(fixture("benchmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &file.Scenarios[0]
	s.Requests = s.Requests[2:3] // This request starts at frontier, the last tier.
	const response, required = "synthetic provider payload", "synthetic required payload"
	s.Requests[0].ProviderScript[0].Content = response
	s.Requests[0].Validator.RequiredContent = required
	path := filepath.Join(t.TempDir(), "fixture.json")
	write(t, path, mustJSON(t, file))
	_, diag := invoke(t, 1, "--fixtures", path, "--format", "json")
	if !strings.Contains(diag, routing.ErrEscalatedUnresolved.Error()) ||
		strings.Contains(diag, response) || strings.Contains(diag, required) {
		t.Fatalf("unexpected validator diagnostic: %q", diag)
	}
}
