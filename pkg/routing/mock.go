package routing

import (
	"context"
	"fmt"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// NewMockProvider creates a deterministic offline provider with optional scripted steps.
func NewMockProvider(seed int64, tiers []TierConfig, scripts map[string][]MockStep) (*MockProvider, error) {
	if err := ValidateTiers(tiers); err != nil {
		return nil, err
	}
	tierMap := make(map[telemetry.Tier]TierConfig, len(tiers))
	for _, t := range tiers {
		tierMap[t.Tier] = t
	}

	var copiedScripts map[string][]MockStep
	if scripts != nil {
		copiedScripts = make(map[string][]MockStep, len(scripts))
		for reqID, steps := range scripts {
			copied := make([]MockStep, len(steps))
			for i, step := range steps {
				if step.Attempt != int64(i+1) {
					return nil, fmt.Errorf("script %q step %d has attempt %d: %w", reqID, i, step.Attempt, ErrInvalidInput)
				}
				if _, ok := tierMap[step.Tier]; !ok {
					return nil, fmt.Errorf("script %q step %d has unknown tier %q: %w", reqID, i, step.Tier, ErrInvalidInput)
				}
				switch step.Outcome {
				case "success", "timeout", "validator_failure":
				case "http_error":
					if step.HTTPStatus == nil {
						return nil, fmt.Errorf("script %q step %d http_error requires http_status: %w", reqID, i, ErrInvalidInput)
					}
				default:
					return nil, fmt.Errorf("script %q step %d has unknown outcome %q: %w", reqID, i, step.Outcome, ErrInvalidInput)
				}
				copied[i] = cloneMockStep(step)
			}
			copiedScripts[reqID] = copied
		}
	}

	return &MockProvider{
		Seed:     seed,
		tiers:    tierMap,
		scripts:  copiedScripts,
		counters: make(map[string]int64),
	}, nil
}

// NewBaselineMockProvider creates a mock provider that ignores scripted tier mismatches.
func NewBaselineMockProvider(seed int64, tiers []TierConfig, scripts map[string][]MockStep) (*MockProvider, error) {
	m, err := NewMockProvider(seed, tiers, scripts)
	if err != nil {
		return nil, err
	}
	m.baseline = true
	return m, nil
}

func cloneMockStep(step MockStep) MockStep {
	cp := step
	if step.HTTPStatus != nil {
		v := *step.HTTPStatus
		cp.HTTPStatus = &v
	}
	if step.Usage != nil {
		v := *step.Usage
		cp.Usage = &v
	}
	if step.LatencyMs != nil {
		v := *step.LatencyMs
		cp.LatencyMs = &v
	}
	return cp
}

// Complete executes one deterministic mock completion attempt.
func (m *MockProvider) Complete(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tierConfig, ok := m.tiers[tier]
	if !ok {
		return Response{}, fmt.Errorf("unknown tier %q: %w", tier, ErrInvalidInput)
	}

	attempt, ok := AttemptFromContext(ctx)
	if !ok {
		m.counters[req.ID]++
		attempt = m.counters[req.ID]
	}

	latency, err := SimulatedLatency(m.Seed, req.ID, tierConfig, attempt)
	if err != nil {
		return Response{}, err
	}

	resp := Response{
		Tier:      tier,
		LatencyMs: latency,
	}

	if m.scripts == nil {
		input, err := PromptTokens(req)
		if err != nil {
			return Response{}, err
		}
		resp.Content = "OK"
		resp.Usage = telemetry.TokenUsage{
			InputTokens:  input,
			OutputTokens: min(int64(1), req.MaxOutputTokens),
		}
		return resp, nil
	}

	script := m.scripts[req.ID]
	if attempt < 1 || attempt > int64(len(script)) {
		return Response{}, fmt.Errorf("missing mock step for request %q attempt %d: %w", req.ID, attempt, ErrProvider)
	}

	step := script[attempt-1]
	if !m.baseline && step.Tier != tier {
		return Response{}, fmt.Errorf("mock step tier %q does not match requested tier %q: %w", step.Tier, tier, ErrProvider)
	}

	if step.LatencyMs != nil {
		resp.LatencyMs = *step.LatencyMs
	}
	if step.Usage == nil {
		resp.UsageMissing = true
	} else {
		resp.Usage = *step.Usage
	}
	resp.Content = step.Content

	switch step.Outcome {
	case "timeout":
		return resp, ErrTimeout
	case "http_error":
		return resp, &HTTPError{StatusCode: *step.HTTPStatus}
	default:
		return resp, nil
	}
}
