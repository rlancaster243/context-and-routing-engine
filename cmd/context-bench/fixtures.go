package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rlancaster243/context-and-routing-engine/pkg/ctxengine"
	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
)

// errInput marks usage, invalid-input, and I/O failures (exit code 2).
var errInput = errors.New("invalid input")

type fixtureConstraint struct {
	ID   string
	Text string
}

type fixturePolicy struct {
	HighWatermarkTokens int64
	LowWatermarkTokens  int64
	MinRecentTurns      int
}

type fixtureRouting struct {
	ID              string
	Difficulty      string
	Risk            string
	MaxCostMicroUSD int64
	MaxOutputTokens int64
}

type fixtureTurn struct {
	TurnIndex int `json:"turn_index"`
	Role      string
	Content   string
	Kind      string `json:"kind"`
}

type fixtureMutation struct {
	ConstraintID    string `json:"constraint_id"`
	Action          string `json:"action"`
	ReplacementText string `json:"replacement_text"`
}

type fixtureInvalidInput struct {
	Target string `json:"target"`
	Raw    string `json:"raw"`
}

// fixtureSession mirrors the session object documented in testdata/ctxengine.
// Documentation-only members are decoded as raw JSON so that unknown fields are
// still rejected at every other level.
type fixtureSession struct {
	SessionID        string              `json:"session_id"`
	SystemPrompt     string              `json:"SystemPrompt"`
	Constraints      []fixtureConstraint `json:"constraints"`
	ActiveGoals      []string            `json:"active_goals"`
	OpenInvariants   []string            `json:"open_invariants"`
	CompactionPolicy fixturePolicy       `json:"CompactionPolicy"`
	Routing          fixtureRouting      `json:"routing"`
	Turns            []fixtureTurn       `json:"turns"`
	Mutation         *fixtureMutation    `json:"mutation"`
	Expected         json.RawMessage     `json:"expected"`
	Projection       json.RawMessage     `json:"projection"`
	Notes            json.RawMessage     `json:"notes"`
	RepeatedArtifact json.RawMessage     `json:"repeated_artifact"`
	InvalidInput     json.RawMessage     `json:"invalid_input"`
	MissingRefID     json.RawMessage     `json:"missing_ref_id"`
}

type fixtureDoc struct {
	Seed        int64            `json:"seed"`
	Synthetic   bool             `json:"synthetic"`
	Sessions    []fixtureSession `json:"sessions"`
	Conventions json.RawMessage  `json:"conventions"`
}

func (s fixtureSession) policy() ctxengine.CompactionPolicy {
	return ctxengine.CompactionPolicy{
		HighWatermarkTokens: s.CompactionPolicy.HighWatermarkTokens,
		LowWatermarkTokens:  s.CompactionPolicy.LowWatermarkTokens,
		MinRecentTurns:      s.CompactionPolicy.MinRecentTurns,
	}
}

func (s fixtureSession) constraints() []ctxengine.Constraint {
	out := make([]ctxengine.Constraint, len(s.Constraints))
	for i, c := range s.Constraints {
		out[i] = ctxengine.Constraint{ID: c.ID, Text: c.Text}
	}
	return out
}

// readInput captures the identity from the same descriptor used for the read.
func readInput(path string) ([]byte, pathIdentity, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, pathIdentity{}, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, pathIdentity{}, err
	}
	data, err := io.ReadAll(file)
	return data, pathIdentity{info: info}, err
}

// loadFixtures reads and strictly parses one fixture document.
func loadFixtures(path string) (*fixtureDoc, pathIdentity, error) {
	data, identity, err := readInput(path)
	if err != nil {
		return nil, pathIdentity{}, fmt.Errorf("%w: read fixtures %s: %s", errInput, displayPath(path), scrub(err, path))
	}
	doc, err := parseFixtures(data, displayPath(path))
	return doc, identity, err
}

func parseFixtures(data []byte, name string) (*fixtureDoc, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc fixtureDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: decode fixtures %s: %v", errInput, name, err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing data in fixtures %s", errInput, name)
	}
	if len(doc.Sessions) == 0 {
		return nil, fmt.Errorf("%w: fixtures %s contain no sessions", errInput, name)
	}
	return &doc, nil
}

func validRole(r string) bool {
	return r == "user" || r == "assistant" || r == "tool" || r == "system"
}

// validateSession checks policy, routing limits, turn kinds, and roles.
func validateSession(s fixtureSession) error {
	if s.SessionID == "" {
		return fmt.Errorf("%w: session with empty session_id", errInput)
	}
	if err := s.policy().Validate(); err != nil {
		return fmt.Errorf("%w: session %s: %v", errInput, s.SessionID, err)
	}
	if s.Routing.MaxCostMicroUSD < 0 {
		return fmt.Errorf("%w: session %s: negative routing MaxCostMicroUSD", errInput, s.SessionID)
	}
	if s.Routing.MaxOutputTokens < 0 {
		return fmt.Errorf("%w: session %s: negative routing MaxOutputTokens", errInput, s.SessionID)
	}
	for _, t := range s.Turns {
		if t.Kind != ctxengine.ArtifactKindToolOutput && t.Kind != ctxengine.ArtifactKindTurn {
			return fmt.Errorf("%w: session %s turn %d: unknown kind %q", errInput, s.SessionID, t.TurnIndex, t.Kind)
		}
		if !validRole(t.Role) {
			return fmt.Errorf("%w: session %s turn %d: unknown role %q", errInput, s.SessionID, t.TurnIndex, t.Role)
		}
	}
	if len(s.Turns) == 0 {
		return fmt.Errorf("%w: session %s has no turns", errInput, s.SessionID)
	}
	if m := s.Mutation; m != nil {
		if m.Action != mutationDrop && m.Action != mutationAlter {
			return fmt.Errorf("%w: session %s: unknown mutation action %q", errInput, s.SessionID, m.Action)
		}
		if s.constraintIndex(m.ConstraintID) < 0 {
			return fmt.Errorf("%w: session %s: mutation constraint_id %q is not a session constraint", errInput, s.SessionID, m.ConstraintID)
		}
	}
	return nil
}

const (
	mutationDrop  = "drop"
	mutationAlter = "alter"
)

// constraintIndex returns the position of the constraint with the given ID in
// the session constraints list, or -1.
func (s fixtureSession) constraintIndex(id string) int {
	for i, c := range s.Constraints {
		if c.ID == id {
			return i
		}
	}
	return -1
}

// apply returns a copy of msgs with the simulated mutation applied to
// the pinned constraint message. Pinned messages lead the list: constraints in
// order, then goals, then invariants. msgs itself is never modified.
func (m fixtureMutation) apply(s fixtureSession, msgs []ctxengine.Message) []ctxengine.Message {
	out := make([]ctxengine.Message, len(msgs))
	copy(out, msgs)
	idx := s.constraintIndex(m.ConstraintID)
	if idx < 0 || idx >= len(out) {
		return out
	}
	switch m.Action {
	case mutationDrop:
		out = append(out[:idx], out[idx+1:]...)
	case mutationAlter:
		out[idx].Content = m.ReplacementText
	}
	return out
}

// loadTiers reads and strictly parses routing tiers.
func loadTiers(path string) ([]routing.TierConfig, pathIdentity, error) {
	data, identity, err := readInput(path)
	if err != nil {
		err = fmt.Errorf("read tiers %s: %w", path, err)
	} else {
		tiers, _, parseErr := routing.ParseTiers(data)
		if parseErr == nil {
			return tiers, identity, nil
		}
		err = parseErr
	}
	return nil, pathIdentity{}, fmt.Errorf("%w: tiers %s: %s", errInput, displayPath(path), scrub(err, path))
}

// scrub renders err with path replaced by its display form, so messages never
// carry absolute paths.
func scrub(err error, path string) string {
	return strings.ReplaceAll(err.Error(), path, displayPath(path))
}
