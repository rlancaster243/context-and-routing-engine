package routing

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type failingLedger struct{}

var _ telemetry.Ledger = failingLedger{}

func (failingLedger) AppendJSONL(any) error {
	return errors.New("append failed")
}

func (failingLedger) RecordRouting(telemetry.RoutingRecord) error {
	return errors.New("record failed")
}

func (failingLedger) ExportJSON() ([]byte, error) {
	return nil, errors.New("export failed")
}

func TestProviderPanicReconciles(t *testing.T) {
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		panic("provider exploded")
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, rec, err := e.Execute(context.Background(), testRequest("req-panic"), nil)
	if !errors.Is(err, ErrProviderPanic) {
		t.Fatalf("err = %v, want ErrProviderPanic", err)
	}
	if rec.CostMicroUSD != 106 {
		t.Fatalf("cost = %d, want 106", rec.CostMicroUSD)
	}
	assertSettled(t, e)
}

func TestCanceledBeforeDispatch(t *testing.T) {
	called := 0
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		called++
		return Response{Content: "ok"}, nil
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err = e.Execute(ctx, testRequest("req-cancel-pre"), nil)
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("err = %v, want ErrCanceled", err)
	}
	if called != 0 {
		t.Fatalf("provider called %d times, want 0", called)
	}
	if snap := e.Snapshot(); snap != (BudgetSnapshot{}) {
		t.Fatalf("snapshot = %+v, want all zero", snap)
	}
	recs, err := telemetry.ReadJSONL[telemetry.RoutingRecord](e.Ledger())
	if err != nil {
		t.Fatalf("ReadJSONL: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("ledger records = %d, want 1", len(recs))
	}
}

func TestCanceledDuringDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called := 0
	p := providerFunc(func(c context.Context, _ telemetry.Tier, _ Request) (Response, error) {
		called++
		cancel()
		return Response{UsageMissing: true}, c.Err()
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, rec, err := e.Execute(ctx, testRequest("req-cancel-mid"), nil)
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("err = %v, want ErrCanceled", err)
	}
	if called != 1 {
		t.Fatalf("provider called %d times, want 1", called)
	}
	if rec.CostMicroUSD != 106 {
		t.Fatalf("cost = %d, want 106", rec.CostMicroUSD)
	}
	if snap := e.Snapshot(); snap.SettledCostMicroUSD != 106 {
		t.Fatalf("settled cost = %d, want 106", snap.SettledCostMicroUSD)
	}
	assertSettled(t, e)
}

func TestReconcileExactlyOnce(t *testing.T) {
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		return Response{Content: "ok"}, nil
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	st := &execState{req: testRequest("req-once"), prompt: 14, chain: []telemetry.Tier{}}
	res, err := e.reserve(st, e.index[telemetry.TierFast])
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	res.dispatched = true
	resp := Response{Usage: telemetry.TokenUsage{InputTokens: 14, OutputTokens: 8}}
	if _, err := e.reconcile(st, res, resp); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	snap1 := e.Snapshot()
	if _, err := e.reconcile(st, res, resp); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	snap2 := e.Snapshot()
	if snap2 != snap1 {
		t.Fatalf("snapshot changed after second reconcile: %+v != %+v", snap2, snap1)
	}

	res2, err := e.reserve(st, e.index[telemetry.TierFast])
	if err != nil {
		t.Fatalf("second reserve: %v", err)
	}
	if _, err := e.reconcile(st, res2, Response{}); err != nil {
		t.Fatalf("undispatched reconcile: %v", err)
	}
	if snap3 := e.Snapshot(); snap3 != snap1 {
		t.Fatalf("undispatched reconcile changed settled state: %+v != %+v", snap3, snap1)
	}
}

func TestNonRetryableHTTPError(t *testing.T) {
	called := 0
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		called++
		return Response{}, &HTTPError{StatusCode: 400}
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, _, err = e.Execute(context.Background(), testRequest("req-400"), nil)
	if called != 1 {
		t.Fatalf("provider called %d times, want 1", called)
	}
	if !errors.Is(err, ErrProvider) {
		t.Fatalf("err = %v, want ErrProvider", err)
	}
	if code := ExitCode(err); code != 2 {
		t.Fatalf("ExitCode = %d, want 2", code)
	}
	assertSettled(t, e)
}

func TestLedgerFailure(t *testing.T) {
	tiers := testTiers(t)
	mock, err := NewMockProvider(1, tiers, nil)
	if err != nil {
		t.Fatalf("NewMockProvider: %v", err)
	}
	e, err := NewRouter(Config{
		Tiers:    tiers,
		Policy:   testPolicy(),
		Provider: mock,
		Ledger:   failingLedger{},
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, _, err = e.Execute(context.Background(), testRequest("req-ledger-fail"), nil)
	if !errors.Is(err, ErrLedger) {
		t.Fatalf("err = %v, want ErrLedger", err)
	}
	if snap := e.Snapshot(); snap.OutstandingReservations != 0 {
		t.Fatalf("outstanding reservations = %d, want 0", snap.OutstandingReservations)
	}
}

func TestFinalCostOverflow(t *testing.T) {
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		return Response{
			Content: "ok",
			Usage:   telemetry.TokenUsage{InputTokens: math.MaxInt64},
		}, nil
	})
	tiers := testTiers(t)
	tiers[0].InputMicroUSDPerMillion = 2000000
	e, err := NewRouter(Config{Tiers: tiers, Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, _, err = e.Execute(context.Background(), testRequest("req-overflow"), nil)
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("err = %v, want ErrOverflow", err)
	}
	if code := ExitCode(err); code != 2 {
		t.Fatalf("ExitCode = %d, want 2", code)
	}
	assertSettled(t, e)
}

func TestProviderErrorWithoutUsageChargesReservation(t *testing.T) {
	p := providerFunc(func(context.Context, telemetry.Tier, Request) (Response, error) {
		return Response{}, &HTTPError{StatusCode: 400}
	})
	e, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: p})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	_, rec, err := e.Execute(context.Background(), testRequest("req-error-no-usage"), nil)
	if err == nil {
		t.Fatalf("expected error, got nil")
	}
	if rec.CostMicroUSD != 106 {
		t.Fatalf("rec.CostMicroUSD = %d, want 106", rec.CostMicroUSD)
	}
	assertSettled(t, e)
}
