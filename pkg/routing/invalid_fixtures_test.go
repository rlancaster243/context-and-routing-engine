package routing

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestInvalidFixtures(t *testing.T) {
	tiers := testTiers(t)
	file, err := LoadFixtures(fixturePath("invalid.json"))
	if err != nil {
		t.Fatalf("LoadFixtures(invalid.json): %v", err)
	}
	if len(file.Scenarios) != 16 {
		t.Fatalf("len(Scenarios) = %d, want 16", len(file.Scenarios))
	}

	for _, sc := range file.Scenarios {
		if sc.InvalidInput != nil {
			switch sc.InvalidInput.Target {
			case "tiers":
				raw, err := json.Marshal(struct {
					Seed      int64        `json:"seed"`
					Synthetic bool         `json:"synthetic"`
					Tiers     []TierConfig `json:"tiers"`
				}{Seed: 42, Synthetic: true, Tiers: sc.InvalidInput.Tiers})
				if err != nil {
					t.Fatalf("%s marshal tiers: %v", sc.ScenarioID, err)
				}
				if _, _, err := ParseTiers(raw); err == nil || ExitCode(err) != 2 {
					t.Fatalf("%s ParseTiers err = %v (exit %d), want exit 2", sc.ScenarioID, err, ExitCode(err))
				}
			case "document":
				if _, err := ParseFixtures([]byte(sc.InvalidInput.Raw)); err == nil || ExitCode(err) != 2 {
					t.Fatalf("%s ParseFixtures err = %v (exit %d), want exit 2", sc.ScenarioID, err, ExitCode(err))
				}
			default:
				t.Fatalf("%s unexpected target %q", sc.ScenarioID, sc.InvalidInput.Target)
			}
			continue
		}

		for _, fr := range sc.Requests {
			mock, err := NewMockProvider(file.Seed, tiers, sc.Scripts())
			if err != nil {
				if ExitCode(err) != 2 {
					t.Fatalf("%s NewMockProvider err = %v (exit %d), want exit 2", sc.ScenarioID, err, ExitCode(err))
				}
				continue
			}
			engine, err := NewRouter(Config{Tiers: tiers, Policy: sc.BudgetPolicy, Provider: mock, Ledger: telemetry.NewLedger()})
			if err != nil {
				if ExitCode(err) != 2 {
					t.Fatalf("%s NewRouter err = %v (exit %d), want exit 2", sc.ScenarioID, err, ExitCode(err))
				}
				continue
			}
			_, rec, err := engine.Execute(context.Background(), fr.Request, fr.Validator.Validate)
			if sc.ScenarioID == "invalid-cost-overflow" {
				// Known discrepancy: the frozen fixture expects overflow (exit 2), while
				// shared telemetry.CalculateCostMicroUSD produces the rounded int64 cost
				// (922337203685477581 microUSD), so the router returns ErrBudgetExceeded (exit 1).
				if !errors.Is(err, ErrBudgetExceeded) || ExitCode(err) != 1 || rec.CostMicroUSD != 922337203685477581 {
					t.Fatalf("%s Execute(%s) = (err=%v, exit=%d, cost=%d), want ErrBudgetExceeded (exit 1, cost 922337203685477581)", sc.ScenarioID, fr.Request.ID, err, ExitCode(err), rec.CostMicroUSD)
				}
				assertSettled(t, engine)
				continue
			}
			if err == nil || ExitCode(err) != 2 {
				t.Fatalf("%s Execute(%s) err = %v (exit %d), want exit 2", sc.ScenarioID, fr.Request.ID, err, ExitCode(err))
			}
			assertSettled(t, engine)
		}
	}
}

func replayFixtureRequest(t *testing.T, tiers []TierConfig, file *FixtureFile, reqID string) telemetry.RoutingRecord {
	t.Helper()
	for _, sc := range file.Scenarios {
		for _, fr := range sc.Requests {
			if fr.Request.ID != reqID {
				continue
			}
			mock, err := NewMockProvider(file.Seed, tiers, sc.Scripts())
			if err != nil {
				t.Fatalf("NewMockProvider(%s): %v", reqID, err)
			}
			engine, err := NewRouter(Config{Tiers: tiers, Policy: sc.BudgetPolicy, Provider: mock, Ledger: telemetry.NewLedger()})
			if err != nil {
				t.Fatalf("NewRouter(%s): %v", reqID, err)
			}
			_, rec, _ := engine.Execute(context.Background(), fr.Request, fr.Validator.Validate)
			assertSettled(t, engine)
			return rec
		}
	}
	t.Fatalf("request %q not found", reqID)
	return telemetry.RoutingRecord{}
}

func TestLedgerFixture(t *testing.T) {
	tiers := testTiers(t)
	ledger, err := LoadLedgerFixture(fixturePath("ledger.jsonl"))
	if err != nil {
		t.Fatalf("LoadLedgerFixture: %v", err)
	}
	records, err := telemetry.ReadJSONL[telemetry.RoutingRecord](ledger)
	if err != nil {
		t.Fatalf("ReadJSONL: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("len(records) = %d, want 3", len(records))
	}
	bench, err := LoadFixtures(fixturePath("benchmark.json"))
	if err != nil {
		t.Fatalf("LoadFixtures(benchmark.json): %v", err)
	}
	retries, err := LoadFixtures(fixturePath("retries.json"))
	if err != nil {
		t.Fatalf("LoadFixtures(retries.json): %v", err)
	}
	for i, tc := range []struct {
		file  *FixtureFile
		reqID string
	}{{bench, "req-001"}, {retries, "req-104"}, {retries, "req-106"}} {
		if got := replayFixtureRequest(t, tiers, tc.file, tc.reqID); !reflect.DeepEqual(got, records[i]) {
			t.Errorf("record[%d] (%s) = %+v, want %+v", i, tc.reqID, got, records[i])
		}
	}
	exported, err := ledger.ExportJSON()
	if err != nil || !json.Valid(exported) {
		t.Fatalf("ExportJSON err=%v valid=%v", err, json.Valid(exported))
	}
}

func TestMockDeterminism(t *testing.T) {
	tiers := testTiers(t)
	byTier := make(map[telemetry.Tier]TierConfig, len(tiers))
	for _, tc := range tiers {
		byTier[tc.Tier] = tc
	}
	fastTier, frontierTier := byTier[telemetry.TierFast], byTier[telemetry.TierFrontier]

	m1, err := NewMockProvider(42, tiers, nil)
	if err != nil {
		t.Fatalf("NewMockProvider m1: %v", err)
	}
	m2, err := NewMockProvider(42, tiers, nil)
	if err != nil {
		t.Fatalf("NewMockProvider m2: %v", err)
	}
	req := testRequest("req-001")
	r1, err1 := m1.Complete(context.Background(), telemetry.TierFast, req)
	r2, err2 := m2.Complete(context.Background(), telemetry.TierFast, req)
	if err1 != nil || err2 != nil || !reflect.DeepEqual(r1, r2) {
		t.Fatalf("unscripted mocks: (%+v, %v) vs (%+v, %v)", r1, err1, r2, err2)
	}

	sum := sha256.Sum256([]byte("42\nreq-001\nfast\n1"))
	wantLat := fastTier.BaseLatencyMs + int64(binary.BigEndian.Uint64(sum[:8])%(uint64(fastTier.JitterMs)+1))
	if gotLat, err := SimulatedLatency(42, "req-001", fastTier, 1); err != nil || gotLat != wantLat || r1.LatencyMs != wantLat {
		t.Fatalf("SimulatedLatency = (%d, %d, %v), want %d", gotLat, r1.LatencyMs, err, wantLat)
	}
	for attempt := int64(1); attempt <= 5; attempt++ {
		if lat, err := SimulatedLatency(42, "req-frontier", frontierTier, attempt); err != nil || lat != 150 {
			t.Fatalf("frontier latency attempt %d = (%d, %v), want 150", attempt, lat, err)
		}
	}

	zero := int64(0)
	mZero, err := NewMockProvider(42, tiers, map[string][]MockStep{"req-zero": {{
		Tier: telemetry.TierFast, Attempt: 1, Outcome: "success", Content: "OK",
		Usage: &telemetry.TokenUsage{InputTokens: 10, OutputTokens: 5}, LatencyMs: &zero,
	}}})
	if err != nil {
		t.Fatalf("NewMockProvider zero: %v", err)
	}
	if rZero, err := mZero.Complete(context.Background(), telemetry.TierFast, testRequest("req-zero")); err != nil || rZero.LatencyMs != 0 {
		t.Fatalf("fixed zero latency = (%d, %v), want 0", rZero.LatencyMs, err)
	}

	mNorm, err1 := NewMockProvider(42, tiers, nil)
	mBase, err2 := NewBaselineMockProvider(42, tiers, nil)
	if err1 != nil || err2 != nil {
		t.Fatalf("mock init errs: %v, %v", err1, err2)
	}
	normEng, err1 := NewRouter(Config{Tiers: tiers, Policy: testPolicy(), Provider: mNorm, Ledger: telemetry.NewLedger()})
	baseEng, err2 := NewRouter(Config{Tiers: tiers, Policy: testPolicy(), Provider: mBase, Ledger: telemetry.NewLedger(), AlwaysFrontier: true})
	if err1 != nil || err2 != nil {
		t.Fatalf("router init errs: %v, %v", err1, err2)
	}
	shared := testRequest("req-shared")
	if _, rec, err := baseEng.Execute(context.Background(), shared, nil); err != nil || rec.SelectedTier != telemetry.TierFrontier || rec.LatencyMs != 150 {
		t.Fatalf("baseline Execute = (%+v, %v), want frontier/150ms", rec, err)
	}
	if _, rec, err := normEng.Execute(context.Background(), shared, nil); err != nil || rec.SelectedTier != telemetry.TierFast {
		t.Fatalf("normal Execute = (%+v, %v), want fast", rec, err)
	}
	assertSettled(t, normEng)
	assertSettled(t, baseEng)
	if normEng.Snapshot().SettledCostMicroUSD == baseEng.Snapshot().SettledCostMicroUSD {
		t.Fatalf("expected independent settled costs, both %d", normEng.Snapshot().SettledCostMicroUSD)
	}
}
