package main

import (
	"context"
	"fmt"
	"io"

	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func validateFixtures(file *routing.FixtureFile) error {
	if len(file.Scenarios) == 0 {
		return fmt.Errorf("empty scenario list: %w", routing.ErrInvalidInput)
	}
	scenarios := make(map[string]bool)
	for _, s := range file.Scenarios {
		if s.ScenarioID == "" || scenarios[s.ScenarioID] {
			return fmt.Errorf("empty or duplicate scenario ID %q: %w", s.ScenarioID, routing.ErrInvalidInput)
		}
		scenarios[s.ScenarioID] = true
		requests := make(map[string]bool)
		for _, entry := range s.Requests {
			id := entry.Request.ID
			if requests[id] {
				return fmt.Errorf("scenario %q has duplicate request ID %q: %w", s.ScenarioID, id, routing.ErrInvalidInput)
			}
			requests[id] = true
		}
	}
	return nil
}

func checkInvalidInput(input *routing.FixtureInvalidInput) error {
	switch input.Target {
	case "tiers":
		if err := routing.ValidateTiers(input.Tiers); err != nil {
			return err
		}
	case "document":
		if _, err := routing.ParseFixtures([]byte(input.Raw)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown invalid_input target %q: %w", input.Target, routing.ErrInvalidInput)
	}
	return fmt.Errorf("invalid_input target %q parsed successfully: %w", input.Target, routing.ErrInvalidInput)
}

func runScenario(seed int64, tiers []routing.TierConfig, s routing.FixtureScenario, stderr io.Writer) scenarioReport {
	entry := scenarioReport{ID: s.ScenarioID}
	if s.InvalidInput != nil {
		err := checkInvalidInput(s.InvalidInput)
		fmt.Fprintf(stderr, "router-bench: scenario %q: %v\n", s.ScenarioID, err)
		entry.Router = emptyRun()
		entry.Baseline = emptyRun()
		entry.Error = routing.ErrInvalidInput.Error()
		entry.ExitCode = routing.ExitCode(err)
		return entry
	}

	scripts := s.Scripts()
	invalidScripts := make(map[string]error)
	for _, entry := range s.Requests {
		id := entry.Request.ID
		steps := scripts[id]
		err := validateScript(steps)
		if err == nil && len(steps) > 0 {
			// Use the real provider's structural validation for this request alone.
			_, err = routing.NewMockProvider(seed, tiers, map[string][]routing.MockStep{id: steps})
		}
		if err != nil {
			invalidScripts[id] = err
			delete(scripts, id)
		}
	}
	entry.Router = runEngine(seed, tiers, scripts, invalidScripts, s, false, stderr)
	entry.Baseline = runEngine(seed, tiers, scripts, invalidScripts, s, true, stderr)
	entry.ExitCode = max(entry.Router.ExitCode, metricExit(entry.Router.Metrics, entry.Baseline.Metrics, stderr))
	if entry.Baseline.ExitCode == 2 {
		entry.ExitCode = 2
	}
	return entry
}

func emptyRun() engineReport {
	return engineReport{Metrics: summarize(nil), Requests: []requestReport{}}
}

func validateScript(steps []routing.MockStep) error {
	for i, step := range steps {
		if step.LatencyMs != nil && *step.LatencyMs < 0 {
			return fmt.Errorf("script step %d has negative latency: %w", i+1, routing.ErrInvalidInput)
		}
		if step.Usage != nil {
			if _, err := telemetry.TotalTokens(*step.Usage); err != nil {
				return fmt.Errorf("script step %d has invalid token usage: %w", i+1, err)
			}
		}
	}
	return nil
}

func runEngine(seed int64, tiers []routing.TierConfig, scripts map[string][]routing.MockStep, invalidScripts map[string]error, s routing.FixtureScenario, baseline bool, stderr io.Writer) engineReport {
	result := emptyRun()
	newProvider := routing.NewMockProvider
	label := "router"
	if baseline {
		newProvider = routing.NewBaselineMockProvider
		label = "always-frontier"
	}
	provider, err := newProvider(seed, tiers, scripts)
	var engine *routing.Engine
	if err == nil {
		engine, err = routing.NewRouter(routing.Config{
			Tiers: tiers, Policy: s.BudgetPolicy, Provider: provider,
			Ledger: telemetry.NewLedger(), AlwaysFrontier: baseline,
		})
	}
	if err != nil {
		fmt.Fprintf(stderr, "router-bench: scenario %q %s setup: %v\n", s.ScenarioID, label, err)
		result.ExitCode = routing.ExitCode(err)
		result.Error = routing.ErrInvalidInput.Error()
		return result
	}
	// Sequential dispatch makes budget admission deterministic even for concurrent fixtures.
	for _, entry := range s.Requests {
		err := invalidScripts[entry.Request.ID]
		var record telemetry.RoutingRecord
		if err == nil {
			_, record, err = engine.Execute(context.Background(), entry.Request, entry.Validator.Validate)
		} else {
			record.RequestID = entry.Request.ID
			record.FailureReason = routing.ErrInvalidInput.Error()
		}
		code := routing.ExitCode(err)
		result.Requests = append(result.Requests, requestReport{RoutingRecord: record, ExitCode: code})
		result.ExitCode = max(result.ExitCode, code)
		if code != 0 && (!baseline || code == 2) {
			fmt.Fprintf(stderr, "router-bench: scenario %q %s request %q: %v\n", s.ScenarioID, label, entry.Request.ID, record.FailureReason)
		}
	}
	result.Metrics = summarize(result.Requests)
	result.Budget = snapshot(engine.Snapshot())
	return result
}
