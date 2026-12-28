package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type tiersDocument struct {
	Seed      int64        `json:"seed"`
	Synthetic bool         `json:"synthetic"`
	Tiers     []TierConfig `json:"tiers"`
}

func decodeStrict(data []byte, dst any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("expected JSON object: %w", ErrInvalidInput)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode json: %w: %w", ErrInvalidInput, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing json data: %w", ErrInvalidInput)
		}
		return fmt.Errorf("trailing json data: %w: %w", ErrInvalidInput, err)
	}
	return nil
}

// ParseTiers strictly decodes a tiers document and validates its tier configs.
func ParseTiers(data []byte) ([]TierConfig, int64, error) {
	var doc tiersDocument
	if err := decodeStrict(data, &doc); err != nil {
		return nil, 0, err
	}
	if err := ValidateTiers(doc.Tiers); err != nil {
		return nil, 0, err
	}
	return doc.Tiers, doc.Seed, nil
}

// LoadTiers reads and validates a tiers document from path.
func LoadTiers(path string) ([]TierConfig, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read tiers %s: %w", path, err)
	}
	return ParseTiers(data)
}

// ParseFixtures strictly decodes a routing fixture file.
func ParseFixtures(data []byte) (*FixtureFile, error) {
	var ff FixtureFile
	if err := decodeStrict(data, &ff); err != nil {
		return nil, err
	}
	return &ff, nil
}

// LoadFixtures reads and strictly decodes a routing fixture file from path.
func LoadFixtures(path string) (*FixtureFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read fixtures %s: %w", path, err)
	}
	return ParseFixtures(data)
}

// LoadLedgerFixture reads a newline-delimited JSON ledger fixture from path.
func LoadLedgerFixture(path string) (telemetry.Ledger, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ledger fixture %s: %w", path, err)
	}
	l := telemetry.NewLedger()
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			return nil, fmt.Errorf("ledger line %d is blank: %w", i+1, ErrInvalidInput)
		}
		var rec telemetry.RoutingRecord
		if err := decodeStrict(line, &rec); err != nil {
			return nil, fmt.Errorf("ledger line %d: %w", i+1, err)
		}
		if err := l.RecordRouting(rec); err != nil {
			return nil, fmt.Errorf("ledger line %d: %w", i+1, err)
		}
	}
	return l, nil
}
