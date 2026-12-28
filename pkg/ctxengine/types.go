// Package ctxengine manages bounded multi-turn session context with a
// cache-stable pinned prefix, deterministic tiered compaction, and lossless
// content-addressed artifact storage.
package ctxengine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

// Supported artifact kinds.
const (
	ArtifactKindToolOutput = "tool_output"
	ArtifactKindTurn       = "turn"
)

// DefaultSeed is the default deterministic seed recommended for CLI callers.
const DefaultSeed int64 = 42

// Sentinel errors returned by ctxengine operations.
var (
	// ErrArtifactCollision indicates that a RefID already exists with a
	// different full SHA-256 hash or different payload bytes.
	ErrArtifactCollision = errors.New("ctxengine: artifact collision")
	// ErrArtifactCorrupt indicates that an artifact is missing or fails
	// full SHA-256 integrity verification on retrieval.
	ErrArtifactCorrupt = errors.New("ctxengine: artifact corrupt")
	// ErrConstraintViolation indicates that pinned prefix content or a
	// pinned constraint, active goal, or open invariant was dropped or altered.
	ErrConstraintViolation = errors.New("ctxengine: constraint violation")
	// ErrInvalidInput indicates invalid configuration, policy, or argument input.
	ErrInvalidInput = errors.New("ctxengine: invalid input")
)

// Constraint is a pinned rule that must remain byte-identical across compactions.
type Constraint struct {
	ID   string // e.g. "INV-01"
	Text string // byte-identical post-compact
}

// Message is a single turn or system entry in an assembled prompt.
type Message struct {
	Role    string
	Content string
}

// ArtifactRef is a compact, content-addressed reference to an evicted payload.
type ArtifactRef struct {
	RefID          string `json:"ref_id"` // SHA256[:16]
	Kind           string `json:"kind"`   // tool_output|turn
	Summary        string `json:"summary"`
	OriginalTokens int64  `json:"original_tokens"`
	SHA256         string `json:"sha256"`
}

// ArtifactStore stores and retrieves canonical UTF-8 artifact payloads by RefID.
type ArtifactStore interface {
	Put(kind, raw string) (ArtifactRef, error)
	Get(refID string) (string, error)
}

// CompactionPolicy configures token watermarks and recent-turn retention.
type CompactionPolicy struct {
	HighWatermarkTokens int64
	LowWatermarkTokens  int64
	MinRecentTurns      int
}

// Validate checks that policy watermarks and recent-turn counts are non-negative
// and that LowWatermarkTokens does not exceed HighWatermarkTokens.
func (p CompactionPolicy) Validate() error {
	if p.HighWatermarkTokens < 0 {
		return fmt.Errorf("%w: negative HighWatermarkTokens (%d)", ErrInvalidInput, p.HighWatermarkTokens)
	}
	if p.LowWatermarkTokens < 0 {
		return fmt.Errorf("%w: negative LowWatermarkTokens (%d)", ErrInvalidInput, p.LowWatermarkTokens)
	}
	if p.LowWatermarkTokens > p.HighWatermarkTokens {
		return fmt.Errorf("%w: LowWatermarkTokens (%d) exceeds HighWatermarkTokens (%d)", ErrInvalidInput, p.LowWatermarkTokens, p.HighWatermarkTokens)
	}
	if p.MinRecentTurns < 0 {
		return fmt.Errorf("%w: negative MinRecentTurns (%d)", ErrInvalidInput, p.MinRecentTurns)
	}
	return nil
}

// CompactionRecord is the flat audit record emitted once per compaction.
type CompactionRecord struct {
	SessionID           string   `json:"session_id"`
	TurnIndex           int      `json:"turn_index"`
	EvictedRefIDs       []string `json:"evicted_ref_ids"`
	TokensBefore        int64    `json:"tokens_before"`
	TokensAfter         int64    `json:"tokens_after"`
	PrefixCacheHitRatio float64  `json:"prefix_cache_hit_ratio"`
	ConstraintsRetained bool     `json:"constraints_retained"`
	CompactionLatencyMs int64    `json:"compaction_latency_ms"`
}

// RecordCompaction validates and writes one CompactionRecord via w.AppendJSONL.
func RecordCompaction(w telemetry.JSONLWriter, rec CompactionRecord) error {
	if w == nil {
		return fmt.Errorf("%w: nil JSONLWriter", ErrInvalidInput)
	}
	if rec.TurnIndex < 0 || rec.TokensBefore < 0 || rec.TokensAfter < 0 || rec.CompactionLatencyMs < 0 {
		return fmt.Errorf("%w: negative numeric field in compaction record", ErrInvalidInput)
	}
	if math.IsNaN(rec.PrefixCacheHitRatio) || math.IsInf(rec.PrefixCacheHitRatio, 0) ||
		rec.PrefixCacheHitRatio < 0 || rec.PrefixCacheHitRatio > 1 {
		return fmt.Errorf("%w: invalid prefix_cache_hit_ratio %v", ErrInvalidInput, rec.PrefixCacheHitRatio)
	}
	clone := rec
	if rec.EvictedRefIDs == nil {
		clone.EvictedRefIDs = []string{}
	} else {
		clone.EvictedRefIDs = make([]string, len(rec.EvictedRefIDs))
		copy(clone.EvictedRefIDs, rec.EvictedRefIDs)
	}
	return w.AppendJSONL(clone)
}

// Summarizer produces a compact summary for an evicted payload.
// A nil Summarizer selects the deterministic offline compactor.
type Summarizer func(kind, raw string, maxTokens int) (string, error)

// AssembledPrompt is the domain-native prompt returned by Manager.Assemble.
type AssembledPrompt struct {
	SystemPrompt     string
	Messages         []Message
	ArtifactRefs     []ArtifactRef
	EstimatedTokens  int64
	CompactionRecord *CompactionRecord // nil if none
}

// Manager manages pinned context, active turns, deterministic compaction, and
// lossless artifact retrieval for a session.
type Manager interface {
	SetPinnedPrefix(sys string, c []Constraint) error
	AppendTurn(role, content string) error
	CompactIfNeeded() (*CompactionRecord, error)
	Assemble() (AssembledPrompt, error)
	VerifyConstraints() error
	Retrieve(refID string) (string, error)
}

// TurnMetrics captures per-turn telemetry recorded during Assemble.
type TurnMetrics struct {
	TurnIndex           int     `json:"turn_index"`
	PromptTokens        int64   `json:"prompt_tokens"`
	PrefixCacheHitRatio float64 `json:"prefix_cache_hit_ratio"`
	ConstraintsRetained bool    `json:"constraints_retained"`
	Compacted           bool    `json:"compacted"`
	CompactionLatencyMs int64   `json:"compaction_latency_ms"`
}

// SessionMetrics captures aggregate per-session telemetry.
type SessionMetrics struct {
	SessionID              string  `json:"session_id"`
	TurnCount              int     `json:"turn_count"`
	CompactionCount        int     `json:"compaction_count"`
	PeakPromptTokens       int64   `json:"peak_prompt_tokens"`
	CumulativePromptTokens int64   `json:"cumulative_prompt_tokens"`
	AvgPrefixCacheHitRatio float64 `json:"avg_prefix_cache_hit_ratio"`
	ConstraintRetention    float64 `json:"constraint_retention_rate"`
	CompactionLatencyP50Ms *int64  `json:"compaction_latency_p50_ms"`
	CompactionLatencyP95Ms *int64  `json:"compaction_latency_p95_ms"`
	TotalCompactionMs      int64   `json:"total_compaction_ms"`
}

// CompactionLatencyMs computes deterministic offline simulated compaction
// latency in milliseconds:
//
//	h = sha256(decimal seed + "\n" + session_id + "\n" + decimal turn_index)
//	latency = 1 + (tokensBefore + 999) / 1000 + int64(h[0] % 3)
func CompactionLatencyMs(seed int64, sessionID string, turnIndex int, tokensBefore int64) int64 {
	if tokensBefore < 0 {
		tokensBefore = 0
	}
	input := strconv.FormatInt(seed, 10) + "\n" + sessionID + "\n" + strconv.Itoa(turnIndex)
	h := sha256.Sum256([]byte(input))
	return 1 + (tokensBefore+999)/1000 + int64(h[0]%3)
}

func validArtifactKind(kind string) bool {
	return kind == ArtifactKindToolOutput || kind == ArtifactKindTurn
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func round6(v float64) float64 {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	return math.Round(v*1e6) / 1e6
}

// deterministicSummarize produces a bounded, UTF-8-safe summary without external calls.
func deterministicSummarize(kind, raw string, maxTokens int) string {
	if maxTokens <= 0 {
		maxTokens = 8
	}
	maxBytes := maxTokens * 4
	clean := strings.Join(strings.Fields(raw), " ")
	if clean == "" {
		clean = kind + " (empty)"
	}
	if len(clean) <= maxBytes {
		return clean
	}
	if maxBytes <= 3 {
		return truncateUTF8(clean, maxBytes)
	}
	return truncateUTF8(clean, maxBytes-3) + "..."
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		n = i
	}
	if n == 0 && maxBytes > 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= maxBytes {
			return s[:size]
		}
		return ""
	}
	return s[:n]
}
