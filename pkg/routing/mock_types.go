package routing

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// MockStep is one scripted outcome for a mock provider attempt.
type MockStep struct {
	Tier       telemetry.Tier        `json:"tier"`
	Attempt    int64                 `json:"attempt"`
	Outcome    string                `json:"outcome"`
	HTTPStatus *int                  `json:"http_status"`
	Usage      *telemetry.TokenUsage `json:"usage"`
	Content    string                `json:"content"`
	LatencyMs  *int64                `json:"latency_ms,omitempty"`
}

// UnmarshalJSON decodes a MockStep and rejects an explicit null latency_ms field.
func (s *MockStep) UnmarshalJSON(data []byte) error {
	type plain MockStep
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if v, ok := fields["latency_ms"]; ok && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return fmt.Errorf("mock step latency_ms must not be null: %w", ErrInvalidInput)
	}
	*s = MockStep(p)
	return nil
}

// MockProvider is a deterministic offline provider.
type MockProvider struct {
	Seed     int64
	mu       sync.Mutex
	tiers    map[telemetry.Tier]TierConfig
	scripts  map[string][]MockStep
	counters map[string]int64
	baseline bool
}

// SimulatedLatency computes deterministic latency without sleeping.
func SimulatedLatency(seed int64, requestID string, tier TierConfig, attempt int64) (int64, error) {
	if tier.BaseLatencyMs < 0 {
		return 0, fmt.Errorf("base latency must be non-negative: %w", ErrInvalidInput)
	}
	if tier.JitterMs < 0 {
		return 0, fmt.Errorf("jitter latency must be non-negative: %w", ErrInvalidInput)
	}
	key := strconv.FormatInt(seed, 10) + "\n" + requestID + "\n" + string(tier.Tier) + "\n" + strconv.FormatInt(attempt, 10)
	h := sha256.Sum256([]byte(key))
	jitter := int64(binary.BigEndian.Uint64(h[:8]) % (uint64(tier.JitterMs) + 1))
	return add(tier.BaseLatencyMs, jitter)
}
