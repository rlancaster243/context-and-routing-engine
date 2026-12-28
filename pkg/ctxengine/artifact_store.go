package ctxengine

import (
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

const defaultSummaryMaxTokens = 8

type storedArtifact struct {
	ref ArtifactRef
	raw string
}

// MemoryArtifactStore is a concurrency-safe in-memory implementation of ArtifactStore.
type MemoryArtifactStore struct {
	mu              sync.RWMutex
	entries         map[string]storedArtifact
	summarizer      Summarizer
	summaryMaxToken int
}

var _ ArtifactStore = (*MemoryArtifactStore)(nil)

// ArtifactStoreOption configures a MemoryArtifactStore.
type ArtifactStoreOption func(*MemoryArtifactStore)

// WithStoreSummarizer configures an optional Summarizer for Put operations.
// Passing nil uses the deterministic offline summarizer.
func WithStoreSummarizer(fn Summarizer) ArtifactStoreOption {
	return func(s *MemoryArtifactStore) {
		s.summarizer = fn
	}
}

// WithSummaryMaxTokens sets the maximum token budget for generated artifact summaries.
func WithSummaryMaxTokens(maxTokens int) ArtifactStoreOption {
	return func(s *MemoryArtifactStore) {
		if maxTokens > 0 {
			s.summaryMaxToken = maxTokens
		}
	}
}

// NewArtifactStore creates an empty, concurrency-safe in-memory ArtifactStore.
func NewArtifactStore(opts ...ArtifactStoreOption) *MemoryArtifactStore {
	s := &MemoryArtifactStore{
		entries:         make(map[string]storedArtifact),
		summaryMaxToken: defaultSummaryMaxTokens,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Put stores the exact canonical UTF-8 payload under RefID = sha256(raw)[:16].
// Storing identical bytes returns the existing ArtifactRef. If RefID already
// exists with a different full hash or different payload bytes, Put returns
// ErrArtifactCollision.
func (s *MemoryArtifactStore) Put(kind, raw string) (ArtifactRef, error) {
	if !validArtifactKind(kind) {
		return ArtifactRef{}, fmt.Errorf("%w: unsupported artifact kind %q", ErrInvalidInput, kind)
	}
	fullHash := sha256Hex(raw)
	refID := fullHash[:16]

	// Fast path under read lock for already-stored identical content.
	s.mu.RLock()
	if existing, ok := s.entries[refID]; ok {
		s.mu.RUnlock()
		if existing.ref.SHA256 != fullHash || existing.raw != raw {
			return ArtifactRef{}, ErrArtifactCollision
		}
		return existing.ref, nil
	}
	summarizer := s.summarizer
	maxTokens := s.summaryMaxToken
	s.mu.RUnlock()

	var summary string
	if summarizer != nil {
		var err error
		summary, err = summarizer(kind, raw, maxTokens)
		if err != nil {
			return ArtifactRef{}, fmt.Errorf("ctxengine: summarize artifact: %w", err)
		}
		if !utf8.ValidString(summary) || telemetry.EstimateTokens(summary) > int64(maxTokens) {
			summary = deterministicSummarize(kind, raw, maxTokens)
		}
	} else {
		summary = deterministicSummarize(kind, raw, maxTokens)
	}

	ref := ArtifactRef{
		RefID:          refID,
		Kind:           kind,
		Summary:        summary,
		OriginalTokens: telemetry.EstimateTokens(raw),
		SHA256:         fullHash,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.entries[refID]; ok {
		if existing.ref.SHA256 != fullHash || existing.raw != raw {
			return ArtifactRef{}, ErrArtifactCollision
		}
		return existing.ref, nil
	}
	s.entries[refID] = storedArtifact{
		ref: ref,
		raw: raw,
	}
	return ref, nil
}

// Get retrieves the exact canonical UTF-8 payload for refID and verifies its
// full SHA-256 hash. Missing or corrupted entries return ErrArtifactCorrupt.
func (s *MemoryArtifactStore) Get(refID string) (string, error) {
	s.mu.RLock()
	entry, ok := s.entries[refID]
	s.mu.RUnlock()
	if !ok {
		return "", ErrArtifactCorrupt
	}
	if len(entry.ref.SHA256) != 64 || entry.ref.SHA256[:16] != refID {
		return "", ErrArtifactCorrupt
	}
	if sha256Hex(entry.raw) != entry.ref.SHA256 {
		return "", ErrArtifactCorrupt
	}
	return entry.raw, nil
}

// Len returns the number of stored artifacts.
func (s *MemoryArtifactStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// injectEntry places a synthetic entry directly into the store for testing
// corruption and collision detection without altering public behavior.
func (s *MemoryArtifactStore) injectEntry(ref ArtifactRef, raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[ref.RefID] = storedArtifact{
		ref: ref,
		raw: raw,
	}
}
