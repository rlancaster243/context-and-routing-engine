package ctxengine

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestArtifactStoreRoundTripAndIdempotency(t *testing.T) {
	store := NewArtifactStore()

	payloads := []struct {
		kind string
		raw  string
	}{
		{ArtifactKindToolOutput, "Synthetic tool output artifact with multibyte text: 日本語 🧪"},
		{ArtifactKindTurn, "Synthetic turn artifact content."},
		{ArtifactKindTurn, ""},
		{ArtifactKindTurn, "   leading and trailing whitespace   "},
		// NFC vs NFD must produce distinct hashes and distinct RefIDs.
		{ArtifactKindTurn, "Caf\u00e9 r\u00e9sum\u00e9 na\u00efve"},
		{ArtifactKindTurn, "Cafe\u0301 re\u0301sume\u0301 nai\u0308ve"},
	}

	seenRefs := make(map[string]string)
	for _, tc := range payloads {
		ref1, err := store.Put(tc.kind, tc.raw)
		if err != nil {
			t.Fatalf("Put(%q) error = %v", tc.kind, err)
		}
		if len(ref1.RefID) != 16 || len(ref1.SHA256) != 64 || ref1.RefID != ref1.SHA256[:16] {
			t.Fatalf("unexpected ref hashes: %+v", ref1)
		}
		if ref1.Kind != tc.kind {
			t.Fatalf("Kind = %q, want %q", ref1.Kind, tc.kind)
		}
		if ref1.OriginalTokens != telemetry.EstimateTokens(tc.raw) {
			t.Fatalf("OriginalTokens = %d, want %d", ref1.OriginalTokens, telemetry.EstimateTokens(tc.raw))
		}
		if prev, exists := seenRefs[ref1.RefID]; exists {
			t.Fatalf("unexpected duplicate RefID %q for %q and %q", ref1.RefID, prev, tc.raw)
		}
		seenRefs[ref1.RefID] = tc.raw

		// Storing identical content must return the existing reference.
		ref2, err := store.Put(tc.kind, tc.raw)
		if err != nil {
			t.Fatalf("second Put error = %v", err)
		}
		if ref2 != ref1 {
			t.Fatalf("second Put ref = %+v, want %+v", ref2, ref1)
		}

		// Lossless UTF-8 retrieval.
		got, err := store.Get(ref1.RefID)
		if err != nil {
			t.Fatalf("Get(%q) error = %v", ref1.RefID, err)
		}
		if got != tc.raw {
			t.Fatalf("Get(%q) = %q, want %q", ref1.RefID, got, tc.raw)
		}
	}

	if store.Len() != len(payloads) {
		t.Fatalf("store.Len() = %d, want %d", store.Len(), len(payloads))
	}
}

func TestArtifactStoreInvalidKind(t *testing.T) {
	store := NewArtifactStore()
	if _, err := store.Put("binary_blob", "synthetic"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Put(binary_blob) error = %v, want ErrInvalidInput", err)
	}
	if _, err := store.Put("", "synthetic"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("Put(empty kind) error = %v, want ErrInvalidInput", err)
	}
}

func TestArtifactStoreCustomSummarizerAndError(t *testing.T) {
	wantErr := errors.New("summarizer failed")
	failStore := NewArtifactStore(WithStoreSummarizer(func(kind, raw string, maxTokens int) (string, error) {
		return "", wantErr
	}))
	if _, err := failStore.Put(ArtifactKindToolOutput, "payload"); !errors.Is(err, wantErr) {
		t.Fatalf("Put error = %v, want %v", err, wantErr)
	}

	okStore := NewArtifactStore(
		WithSummaryMaxTokens(4),
		WithStoreSummarizer(func(kind, raw string, maxTokens int) (string, error) {
			return fmt.Sprintf("custom:%s:%d", kind, maxTokens), nil
		}),
	)
	ref, err := okStore.Put(ArtifactKindTurn, "synthetic content")
	if err != nil {
		t.Fatalf("Put error = %v", err)
	}
	if ref.Summary != "custom:turn:4" {
		t.Fatalf("Summary = %q, want %q", ref.Summary, "custom:turn:4")
	}
}

func TestArtifactStoreCustomSummarizerBoundsAndUTF8Fallback(t *testing.T) {
	const maxTok = 4
	raw := "Synthetic artifact content that is longer than four tokens for fallback testing."
	wantFallback := deterministicSummarize(ArtifactKindToolOutput, raw, maxTok)

	t.Run("invalid UTF-8 falls back to deterministic summary", func(t *testing.T) {
		store := NewArtifactStore(
			WithSummaryMaxTokens(maxTok),
			WithStoreSummarizer(func(kind, raw string, maxTokens int) (string, error) {
				return "\xff\xfe\xfd", nil
			}),
		)
		ref, err := store.Put(ArtifactKindToolOutput, raw)
		if err != nil {
			t.Fatalf("Put error = %v", err)
		}
		if !utf8.ValidString(ref.Summary) {
			t.Fatalf("Summary is not valid UTF-8: %q", ref.Summary)
		}
		if ref.Summary != wantFallback {
			t.Fatalf("Summary = %q, want fallback %q", ref.Summary, wantFallback)
		}
	})

	t.Run("oversized summary falls back to deterministic summary", func(t *testing.T) {
		store := NewArtifactStore(
			WithSummaryMaxTokens(maxTok),
			WithStoreSummarizer(func(kind, raw string, maxTokens int) (string, error) {
				return strings.Repeat("x", maxTokens*4+1), nil
			}),
		)
		ref, err := store.Put(ArtifactKindToolOutput, raw)
		if err != nil {
			t.Fatalf("Put error = %v", err)
		}
		if telemetry.EstimateTokens(ref.Summary) > int64(maxTok) {
			t.Fatalf("Summary tokens = %d, want <= %d", telemetry.EstimateTokens(ref.Summary), maxTok)
		}
		if ref.Summary != wantFallback {
			t.Fatalf("Summary = %q, want fallback %q", ref.Summary, wantFallback)
		}
	})

	t.Run("exact size limit valid UTF-8 summary is preserved", func(t *testing.T) {
		exact := strings.Repeat("y", maxTok*4)
		store := NewArtifactStore(
			WithSummaryMaxTokens(maxTok),
			WithStoreSummarizer(func(kind, raw string, maxTokens int) (string, error) {
				return exact, nil
			}),
		)
		ref, err := store.Put(ArtifactKindToolOutput, raw)
		if err != nil {
			t.Fatalf("Put error = %v", err)
		}
		if ref.Summary != exact {
			t.Fatalf("Summary = %q, want %q", ref.Summary, exact)
		}
	})

	t.Run("empty payload fallback respects small maxTokens", func(t *testing.T) {
		store := NewArtifactStore(WithSummaryMaxTokens(1))
		ref, err := store.Put(ArtifactKindToolOutput, "")
		if err != nil {
			t.Fatalf("Put error = %v", err)
		}
		if telemetry.EstimateTokens(ref.Summary) > 1 {
			t.Fatalf("empty payload summary %q exceeds 1 token", ref.Summary)
		}
	})
}

func TestArtifactStoreCollisionAndCorruption(t *testing.T) {
	t.Run("missing returns ErrArtifactCorrupt", func(t *testing.T) {
		store := NewArtifactStore()
		if _, err := store.Get("0123456789abcdef"); !errors.Is(err, ErrArtifactCorrupt) {
			t.Fatalf("Get missing = %v, want ErrArtifactCorrupt", err)
		}
	})

	t.Run("corrupted payload returns ErrArtifactCorrupt", func(t *testing.T) {
		store := NewArtifactStore()
		canonical := "Synthetic canonical content."
		hash := sha256Hex(canonical)
		ref := ArtifactRef{
			RefID:          hash[:16],
			Kind:           ArtifactKindToolOutput,
			Summary:        "summary",
			OriginalTokens: telemetry.EstimateTokens(canonical),
			SHA256:         hash,
		}
		store.injectEntry(ref, "Synthetic tampered content.")
		if _, err := store.Get(ref.RefID); !errors.Is(err, ErrArtifactCorrupt) {
			t.Fatalf("Get corrupt = %v, want ErrArtifactCorrupt", err)
		}
	})

	t.Run("collision with different full hash returns ErrArtifactCollision", func(t *testing.T) {
		store := NewArtifactStore()
		incoming := "Synthetic incoming payload."
		inHash := sha256Hex(incoming)
		other := "Synthetic preloaded payload."
		otherHash := sha256Hex(other)
		store.injectEntry(ArtifactRef{
			RefID:          inHash[:16],
			Kind:           ArtifactKindToolOutput,
			Summary:        "preloaded",
			OriginalTokens: telemetry.EstimateTokens(other),
			SHA256:         otherHash,
		}, other)

		if _, err := store.Put(ArtifactKindToolOutput, incoming); !errors.Is(err, ErrArtifactCollision) {
			t.Fatalf("Put collision (different hash) = %v, want ErrArtifactCollision", err)
		}
	})

	t.Run("collision with same recorded hash but different bytes returns ErrArtifactCollision", func(t *testing.T) {
		store := NewArtifactStore()
		incoming := "Synthetic incoming payload with matching recorded hash."
		inHash := sha256Hex(incoming)
		other := "Synthetic different bytes under same recorded hash."
		store.injectEntry(ArtifactRef{
			RefID:          inHash[:16],
			Kind:           ArtifactKindTurn,
			Summary:        "preloaded",
			OriginalTokens: telemetry.EstimateTokens(other),
			SHA256:         inHash,
		}, other)

		if _, err := store.Put(ArtifactKindTurn, incoming); !errors.Is(err, ErrArtifactCollision) {
			t.Fatalf("Put collision (same hash, different bytes) = %v, want ErrArtifactCollision", err)
		}
	})
}

func TestArtifactStoreConcurrent(t *testing.T) {
	const workers = 48 // >= 32 required goroutines
	const sharedCount = 8

	store := NewArtifactStore()
	sharedPayloads := make([]string, sharedCount)
	sharedExpectedRefs := make([]ArtifactRef, sharedCount)
	for i := 0; i < sharedCount; i++ {
		sharedPayloads[i] = fmt.Sprintf("synthetic shared payload %d with unicode 日本語 🧪", i)
		ref, err := store.Put(ArtifactKindToolOutput, sharedPayloads[i])
		if err != nil {
			t.Fatalf("seed Put %d: %v", i, err)
		}
		sharedExpectedRefs[i] = ref
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start

			// Mix concurrent Put and Get on identical payloads.
			for round := 0; round < 10; round++ {
				idx := (id + round) % sharedCount
				ref, err := store.Put(ArtifactKindToolOutput, sharedPayloads[idx])
				if err != nil {
					errCh <- fmt.Errorf("worker %d shared Put: %w", id, err)
					return
				}
				if ref != sharedExpectedRefs[idx] {
					errCh <- fmt.Errorf("worker %d unstable ref: got %+v want %+v", id, ref, sharedExpectedRefs[idx])
					return
				}
				got, err := store.Get(ref.RefID)
				if err != nil {
					errCh <- fmt.Errorf("worker %d shared Get: %w", id, err)
					return
				}
				if got != sharedPayloads[idx] {
					errCh <- fmt.Errorf("worker %d shared Get mismatch", id)
					return
				}

				// Distinct payload per worker and round.
				distinct := fmt.Sprintf("synthetic distinct payload worker=%d round=%d", id, round)
				dRef, err := store.Put(ArtifactKindTurn, distinct)
				if err != nil {
					errCh <- fmt.Errorf("worker %d distinct Put: %w", id, err)
					return
				}
				dRef2, err := store.Put(ArtifactKindTurn, distinct)
				if err != nil {
					errCh <- fmt.Errorf("worker %d distinct Put 2: %w", id, err)
					return
				}
				if dRef != dRef2 {
					errCh <- fmt.Errorf("worker %d distinct unstable ref", id)
					return
				}
				dGot, err := store.Get(dRef.RefID)
				if err != nil {
					errCh <- fmt.Errorf("worker %d distinct Get: %w", id, err)
					return
				}
				if dGot != distinct {
					errCh <- fmt.Errorf("worker %d distinct Get mismatch", id)
					return
				}
			}
		}(g)
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}
	wantLen := sharedCount + workers*10
	if store.Len() != wantLen {
		t.Fatalf("store.Len() = %d, want %d", store.Len(), wantLen)
	}
}
