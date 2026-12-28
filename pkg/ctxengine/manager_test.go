package ctxengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

type failingJSONLWriter struct {
	err   error
	calls int
}

func (f *failingJSONLWriter) AppendJSONL(rec any) error {
	f.calls++
	return f.err
}

func TestManagerWatermarkBoundaries(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "boundary-test",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 100,
			LowWatermarkTokens:  80,
			MinRecentTurns:      1,
		},
		ActiveGoals:    []string{"Complete the synthetic sequence."},
		OpenInvariants: []string{"Preserve the synthetic prefix."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Keep the synthetic boundary exact.", []Constraint{
		{ID: "INV-01", Text: "Keep all synthetic records in order."},
	}); err != nil {
		t.Fatal(err)
	}

	// Pinned tokens = 9 + 9 + 8 + 8 = 34.
	// Turn 0: 65 tokens -> total 99 (below high watermark 100).
	turn0 := strings.Repeat("a", 65*4)
	if err := mgr.AppendTurn("user", turn0); err != nil {
		t.Fatal(err)
	}
	rec, err := mgr.CompactIfNeeded()
	if err != nil || rec != nil {
		t.Fatalf("below watermark: rec=%+v err=%v, want nil, nil", rec, err)
	}

	// Turn 1: 1 token -> total 100 (equal to high watermark; must NOT compact).
	if err := mgr.AppendTurn("assistant", "pref"); err != nil {
		t.Fatal(err)
	}
	rec, err = mgr.CompactIfNeeded()
	if err != nil || rec != nil {
		t.Fatalf("equal watermark: rec=%+v err=%v, want nil, nil", rec, err)
	}
	prompt, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if prompt.CompactionRecord != nil {
		t.Fatalf("equal watermark Assemble compacted unexpectedly: %+v", prompt.CompactionRecord)
	}
	if prompt.EstimatedTokens != 100 {
		t.Fatalf("EstimatedTokens = %d, want 100", prompt.EstimatedTokens)
	}

	// Turn 2: 1 token -> total 101 (strictly greater than 100; must compact).
	if err := mgr.AppendTurn("user", "pref"); err != nil {
		t.Fatal(err)
	}
	prompt, err = mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if prompt.CompactionRecord == nil {
		t.Fatal("expected Assemble to compact at 101 > 100")
	}
	if prompt.EstimatedTokens > 80 {
		t.Fatalf("EstimatedTokens after compaction = %d, want <= 80", prompt.EstimatedTokens)
	}
	if len(prompt.ArtifactRefs) != 1 {
		t.Fatalf("ArtifactRefs count = %d, want 1", len(prompt.ArtifactRefs))
	}
	got, err := mgr.Retrieve(prompt.ArtifactRefs[0].RefID)
	if err != nil || got != turn0 {
		t.Fatalf("Retrieve evicted turn0: got len=%d err=%v", len(got), err)
	}
}

func TestManagerTieredCompactionOrder(t *testing.T) {
	ledger := telemetry.NewLedger()
	mgr, err := NewManager(ManagerConfig{
		SessionID: "tiered-test",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 120,
			LowWatermarkTokens:  70,
			MinRecentTurns:      2,
		},
		Ledger: ledger,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Synthetic system.", []Constraint{
		{ID: "INV-01", Text: "Keep constraints intact."},
	}); err != nil {
		t.Fatal(err)
	}

	userTurn := "Synthetic user turn: " + strings.Repeat("u", 60)
	toolTurn := "Synthetic tool output: " + strings.Repeat("t", 360)
	recent1 := "Recent user turn."
	recent2 := "Recent assistant turn."

	if err := mgr.AppendTurn("user", userTurn); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("tool", toolTurn); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", recent1); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("assistant", recent2); err != nil {
		t.Fatal(err)
	}

	rec, err := mgr.CompactIfNeeded()
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		t.Fatal("expected compaction")
	}
	if rec.TokensAfter > 70 {
		t.Fatalf("TokensAfter = %d, want <= 70", rec.TokensAfter)
	}

	// Tier 1 should evict the tool_output first, leaving the older userTurn
	// intact because evicting tool_output alone brings tokens <= 70.
	if len(rec.EvictedRefIDs) != 1 {
		t.Fatalf("EvictedRefIDs = %v, want 1 tool_output ref", rec.EvictedRefIDs)
	}
	gotTool, err := mgr.Retrieve(rec.EvictedRefIDs[0])
	if err != nil || gotTool != toolTurn {
		t.Fatalf("Retrieve tool output failed: err=%v match=%v", err, gotTool == toolTurn)
	}

	prompt, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	// Verify recent1 and recent2 are preserved verbatim at the end.
	n := len(prompt.Messages)
	if n < 3 || prompt.Messages[n-2].Content != recent1 || prompt.Messages[n-1].Content != recent2 {
		t.Fatalf("recent turns not preserved verbatim: %+v", prompt.Messages)
	}
	// Older user turn should still be verbatim since Tier 1 sufficed.
	foundUser := false
	for _, m := range prompt.Messages {
		if m.Content == userTurn {
			foundUser = true
			break
		}
	}
	if !foundUser {
		t.Fatalf("older user turn was evicted prematurely before Tier 1 sufficed")
	}

	// Verify ledger received exactly 1 CompactionRecord.
	records, err := telemetry.ReadJSONL[CompactionRecord](ledger)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !reflect.DeepEqual(records[0], *rec) {
		t.Fatalf("ledger records = %+v, want [%+v]", records, *rec)
	}
}

func TestManagerPinnedPrefixImmutableAndCopySafety(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "copy-safety",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 60,
			LowWatermarkTokens:  40,
			MinRecentTurns:      1,
		},
		ActiveGoals:    []string{"Goal A"},
		OpenInvariants: []string{"Invariant A"},
	})
	if err != nil {
		t.Fatal(err)
	}
	inputConstraints := []Constraint{{ID: "INV-01", Text: "Verbatim rule."}}
	if err := mgr.SetPinnedPrefix("Pinned sys.", inputConstraints); err != nil {
		t.Fatal(err)
	}
	// Mutating caller's input slice must not alter manager state.
	inputConstraints[0].Text = "MUTATED"
	if err := mgr.VerifyConstraints(); err != nil {
		t.Fatalf("VerifyConstraints failed after caller mutated input slice: %v", err)
	}

	if err := mgr.AppendTurn("tool", strings.Repeat("x", 300)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "short"); err != nil {
		t.Fatal(err)
	}
	p1, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if p1.CompactionRecord == nil || len(p1.ArtifactRefs) == 0 {
		t.Fatal("expected compaction and artifact refs")
	}
	// Mutate every returned slice/pointer.
	p1.Messages[0].Content = "TAMPERED"
	p1.ArtifactRefs[0].RefID = "TAMPERED"
	p1.CompactionRecord.EvictedRefIDs[0] = "TAMPERED"

	// Re-assemble and check internal state is untouched.
	p2, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if p2.Messages[0].Content != "Verbatim rule." {
		t.Fatalf("internal constraint mutated: %q", p2.Messages[0].Content)
	}
	if p2.ArtifactRefs[0].RefID == "TAMPERED" {
		t.Fatal("internal ArtifactRefs mutated")
	}
	recs := mgr.CompactionRecords()
	if recs[0].EvictedRefIDs[0] == "TAMPERED" {
		t.Fatal("internal CompactionRecords mutated")
	}
}

func TestManagerPinnedOverLowWatermark(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "pinned-over-low",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 60,
			LowWatermarkTokens:  30,
			MinRecentTurns:      1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 45 tokens of pinned prefix (> LowWatermark 30, < HighWatermark 60).
	sys := strings.Repeat("p", 180)
	if err := mgr.SetPinnedPrefix(sys, []Constraint{{ID: "INV-01", Text: "Never alter."}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", strings.Repeat("a", 60)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", strings.Repeat("b", 60)); err != nil {
		t.Fatal(err)
	}
	prompt, err := mgr.Assemble()
	if err != nil {
		t.Fatalf("Assemble error = %v", err)
	}
	if err := mgr.VerifyConstraints(); err != nil {
		t.Fatalf("VerifyConstraints error = %v", err)
	}
	if prompt.SystemPrompt != sys {
		t.Fatal("pinned system prompt altered")
	}
	if prompt.CompactionRecord == nil || !prompt.CompactionRecord.ConstraintsRetained {
		t.Fatalf("unexpected compaction record: %+v", prompt.CompactionRecord)
	}
}

func TestManagerRecordCompactionAndLedgerFailure(t *testing.T) {
	// Test nil writer and invalid fields.
	validRec := CompactionRecord{
		SessionID:           "s1",
		TurnIndex:           1,
		EvictedRefIDs:       nil, // should normalize to []string{}
		TokensBefore:        100,
		TokensAfter:         50,
		PrefixCacheHitRatio: 0.25,
		ConstraintsRetained: true,
		CompactionLatencyMs: 2,
	}
	if err := RecordCompaction(nil, validRec); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("RecordCompaction(nil) = %v, want ErrInvalidInput", err)
	}
	badRec := validRec
	badRec.TokensBefore = -1
	if err := RecordCompaction(telemetry.NewLedger(), badRec); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("RecordCompaction(negative) = %v, want ErrInvalidInput", err)
	}

	// Test real FileLedger round-trip.
	path := filepath.Join(t.TempDir(), "compactions.jsonl")
	fl, err := telemetry.NewFileLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordCompaction(fl, validRec); err != nil {
		t.Fatal(err)
	}
	got, err := telemetry.ReadJSONL[CompactionRecord](fl)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].EvictedRefIDs == nil || len(got[0].EvictedRefIDs) != 0 {
		t.Fatalf("FileLedger round-trip = %+v", got)
	}

	// Test ledger write failure on Manager: record must NOT be silently lost.
	writeErr := errors.New("disk full")
	fw := &failingJSONLWriter{err: writeErr}
	mgr, err := NewManager(ManagerConfig{
		SessionID: "ledger-fail",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 30,
			LowWatermarkTokens:  20,
			MinRecentTurns:      1,
		},
		Ledger: fw,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Sys.", nil); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("tool", strings.Repeat("z", 200)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "hi"); err != nil {
		t.Fatal(err)
	}
	rec, err := mgr.CompactIfNeeded()
	if !errors.Is(err, writeErr) {
		t.Fatalf("CompactIfNeeded error = %v, want %v", err, writeErr)
	}
	if rec == nil {
		t.Fatal("expected CompactionRecord to be returned even when ledger write fails")
	}
	if fw.calls != 1 {
		t.Fatalf("ledger calls = %d, want 1", fw.calls)
	}
	if len(mgr.CompactionRecords()) != 1 {
		t.Fatalf("stored records = %d, want 1", len(mgr.CompactionRecords()))
	}
}

func TestManagerTelemetryAndSessionMetrics(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "metrics-test",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 100,
			LowWatermarkTokens:  60,
			MinRecentTurns:      1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("System prefix.", []Constraint{
		{ID: "INV-01", Text: "Rule one."},
	}); err != nil {
		t.Fatal(err)
	}

	// Before any compaction, p50/p95 must be nil.
	empty := mgr.Metrics()
	if empty.CompactionLatencyP50Ms != nil || empty.CompactionLatencyP95Ms != nil {
		t.Fatalf("expected nil p50/p95 before compactions, got %+v", empty)
	}

	// Turn 0 (no compaction).
	if err := mgr.AppendTurn("user", "hello world"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Assemble(); err != nil {
		t.Fatal(err)
	}
	// Turn 1 (triggers compaction).
	if err := mgr.AppendTurn("tool", strings.Repeat("tool ", 120)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("assistant", "ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Assemble(); err != nil {
		t.Fatal(err)
	}

	m := mgr.Metrics()
	if m.TurnCount != 2 || m.CompactionCount != 1 {
		t.Fatalf("unexpected counts: %+v", m)
	}
	if m.PeakPromptTokens <= 0 || m.CumulativePromptTokens < m.PeakPromptTokens {
		t.Fatalf("unexpected token totals: %+v", m)
	}
	if m.ConstraintRetention != 1.0 {
		t.Fatalf("ConstraintRetention = %v, want 1.0", m.ConstraintRetention)
	}
	if m.AvgPrefixCacheHitRatio <= 0 || m.AvgPrefixCacheHitRatio > 1 {
		t.Fatalf("AvgPrefixCacheHitRatio = %v", m.AvgPrefixCacheHitRatio)
	}
	if m.CompactionLatencyP50Ms == nil || m.CompactionLatencyP95Ms == nil {
		t.Fatalf("expected non-nil p50/p95 after compaction: %+v", m)
	}
	if len(mgr.TurnHistory()) != 2 {
		t.Fatalf("TurnHistory len = %d, want 2", len(mgr.TurnHistory()))
	}
}

func TestManagerConcurrent(t *testing.T) {
	const workers = 48 // >= 32 required goroutines
	const turnsPerAppender = 4

	ledger := telemetry.NewLedger()
	mgr, err := NewManager(ManagerConfig{
		SessionID: "concurrent-session",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 300,
			LowWatermarkTokens:  180,
			MinRecentTurns:      2,
		},
		Ledger:         ledger,
		ActiveGoals:    []string{"Maintain concurrent safety."},
		OpenInvariants: []string{"Preserve pinned prefix verbatim."},
	})
	if err != nil {
		t.Fatal(err)
	}
	const wantSys = "Concurrent synthetic system prompt."
	wantConstraints := []Constraint{
		{ID: "INV-01", Text: "Never lose a turn."},
		{ID: "INV-02", Text: "Keep pinned prefix byte-identical."},
	}
	if err := mgr.SetPinnedPrefix(wantSys, wantConstraints); err != nil {
		t.Fatal(err)
	}

	// Track every turn appended so we can verify zero turns are lost.
	var appendedMu sync.Mutex
	appendedTurns := make([]string, 0, workers*turnsPerAppender)

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, workers*4)

	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start

			switch id % 4 {
			case 0:
				// Append tool outputs and user turns.
				for k := 0; k < turnsPerAppender; k++ {
					var role, content string
					if k%2 == 0 {
						role = "tool"
						content = fmt.Sprintf("tool-output worker=%02d step=%d %s", id, k, strings.Repeat("payload ", 30))
					} else {
						role = "user"
						content = fmt.Sprintf("user-turn worker=%02d step=%d", id, k)
					}
					if err := mgr.AppendTurn(role, content); err != nil {
						errCh <- fmt.Errorf("worker %d AppendTurn: %w", id, err)
						return
					}
					appendedMu.Lock()
					appendedTurns = append(appendedTurns, content)
					appendedMu.Unlock()
				}
			case 1:
				// Trigger compactions concurrently.
				for k := 0; k < 4; k++ {
					rec, err := mgr.CompactIfNeeded()
					if err != nil {
						errCh <- fmt.Errorf("worker %d CompactIfNeeded: %w", id, err)
						return
					}
					if rec != nil && !rec.ConstraintsRetained {
						errCh <- fmt.Errorf("worker %d constraints not retained", id)
						return
					}
				}
			case 2:
				// Assemble concurrently and verify pinned prefix is byte-identical.
				for k := 0; k < 4; k++ {
					p, err := mgr.Assemble()
					if err != nil {
						errCh <- fmt.Errorf("worker %d Assemble: %w", id, err)
						return
					}
					if p.SystemPrompt != wantSys {
						errCh <- fmt.Errorf("worker %d SystemPrompt altered: %q", id, p.SystemPrompt)
						return
					}
					if len(p.Messages) < 4 ||
						p.Messages[0].Content != wantConstraints[0].Text ||
						p.Messages[1].Content != wantConstraints[1].Text ||
						p.Messages[2].Content != "Maintain concurrent safety." ||
						p.Messages[3].Content != "Preserve pinned prefix verbatim." {
						errCh <- fmt.Errorf("worker %d pinned messages altered", id)
						return
					}
				}
			case 3:
				// VerifyConstraints and Retrieve any known artifacts concurrently.
				for k := 0; k < 4; k++ {
					if err := mgr.VerifyConstraints(); err != nil {
						errCh <- fmt.Errorf("worker %d VerifyConstraints: %w", id, err)
						return
					}
					p, err := mgr.Assemble()
					if err != nil {
						errCh <- fmt.Errorf("worker %d Assemble for Retrieve: %w", id, err)
						return
					}
					for _, ref := range p.ArtifactRefs {
						raw, err := mgr.Retrieve(ref.RefID)
						if err != nil {
							errCh <- fmt.Errorf("worker %d Retrieve(%s): %w", id, ref.RefID, err)
							return
						}
						if sha256Hex(raw) != ref.SHA256 {
							errCh <- fmt.Errorf("worker %d Retrieve hash mismatch for %s", id, ref.RefID)
							return
						}
					}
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

	// Final verification:
	// 1. Pinned prefix and constraints intact.
	if err := mgr.VerifyConstraints(); err != nil {
		t.Fatalf("final VerifyConstraints: %v", err)
	}
	// 2. Every compaction emitted exactly one audit record to the ledger.
	ledgerRecs, err := telemetry.ReadJSONL[CompactionRecord](ledger)
	if err != nil {
		t.Fatal(err)
	}
	mgrRecs := mgr.CompactionRecords()
	if len(ledgerRecs) != len(mgrRecs) {
		t.Fatalf("ledger record count = %d, manager record count = %d", len(ledgerRecs), len(mgrRecs))
	}
	if len(ledgerRecs) == 0 {
		t.Fatal("expected at least one compaction during concurrent stress test")
	}
	// 3. No turns were lost: every appended turn is either in the final window
	//    or losslessly retrievable from the artifact store.
	finalPrompt, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	present := make(map[string]bool)
	for _, msg := range finalPrompt.Messages {
		present[msg.Content] = true
	}
	for _, ref := range finalPrompt.ArtifactRefs {
		raw, err := mgr.Retrieve(ref.RefID)
		if err != nil {
			t.Fatalf("final Retrieve(%s): %v", ref.RefID, err)
		}
		present[raw] = true
	}
	for _, content := range appendedTurns {
		if !present[content] {
			t.Fatalf("turn lost during concurrent execution: %q", content)
		}
	}
}

func TestManagerTier3RefEvictionAndCustomSummarizer(t *testing.T) {
	summarizerCalls := 0
	mgr, err := NewManager(ManagerConfig{
		SessionID: "tier3-custom",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 50,
			LowWatermarkTokens:  30,
			MinRecentTurns:      1,
		},
		Summarizer: func(kind, raw string, maxTokens int) (string, error) {
			summarizerCalls++
			return fmt.Sprintf("sum(%s):%d", kind, len(raw)), nil
		},
		UseWallClock: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Sys.", []Constraint{{ID: "INV-01", Text: "Pin."}}); err != nil {
		t.Fatal(err)
	}

	// Append many turns so compact references accumulate and Tier 3 must evict
	// oldest compact references from the active window while keeping them retrievable.
	payloads := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("synthetic turn %d %s", i, strings.Repeat("w", 40))
		payloads = append(payloads, p)
		role := "user"
		if i%2 == 0 {
			role = "tool"
		}
		if err := mgr.AppendTurn(role, p); err != nil {
			t.Fatal(err)
		}
		prompt, err := mgr.Assemble()
		if err != nil {
			t.Fatalf("Assemble turn %d: %v", i, err)
		}
		if prompt.EstimatedTokens > 50 {
			t.Fatalf("turn %d: EstimatedTokens = %d, want <= 50", i, prompt.EstimatedTokens)
		}
	}
	if summarizerCalls == 0 {
		t.Fatal("expected custom Summarizer to be called")
	}

	prompt, err := mgr.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	// Every earlier payload must still be either in the window or losslessly retrievable.
	present := make(map[string]bool)
	for _, msg := range prompt.Messages {
		present[msg.Content] = true
	}
	for _, ref := range prompt.ArtifactRefs {
		raw, err := mgr.Retrieve(ref.RefID)
		if err != nil {
			t.Fatalf("Retrieve(%s): %v", ref.RefID, err)
		}
		present[raw] = true
	}
	for i, p := range payloads {
		if !present[p] {
			t.Fatalf("payload %d lost after Tier 3 eviction", i)
		}
	}
}

func TestManagerVerifyConstraintsAllPinnedRegions(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "verify-regions",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 200,
			LowWatermarkTokens:  100,
			MinRecentTurns:      1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Sys.", []Constraint{{ID: "INV-01", Text: "Rule 1."}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedGoalsAndInvariants([]string{"Goal 1."}, []string{"Invariant 1."}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyConstraints(); err != nil {
		t.Fatalf("baseline VerifyConstraints: %v", err)
	}

	// Alter system prompt.
	mgr.pinned.systemPrompt = "Altered."
	if err := mgr.VerifyConstraints(); !errors.Is(err, ErrConstraintViolation) {
		t.Fatalf("system prompt alteration: err=%v, want ErrConstraintViolation", err)
	}
	mgr.pinned.systemPrompt = mgr.baseline.systemPrompt

	// Alter active goal.
	mgr.pinned.activeGoals[0] = "Altered goal."
	if err := mgr.VerifyConstraints(); !errors.Is(err, ErrConstraintViolation) {
		t.Fatalf("active goal alteration: err=%v, want ErrConstraintViolation", err)
	}
	mgr.pinned.activeGoals[0] = mgr.baseline.activeGoals[0]

	// Alter open invariant.
	mgr.pinned.openInvariants[0] = "Altered invariant."
	if err := mgr.VerifyConstraints(); !errors.Is(err, ErrConstraintViolation) {
		t.Fatalf("open invariant alteration: err=%v, want ErrConstraintViolation", err)
	}
}

func TestManagerSeedPreservedVerbatim(t *testing.T) {
	// Pick a session ID where seed 0 and DefaultSeed (42) produce distinct latencies
	// at turn 1 so silent replacement of 0 with 42 would fail this test.
	var diffSession string
	for i := 0; i < 100; i++ {
		cand := fmt.Sprintf("seed-diff-%d", i)
		if CompactionLatencyMs(0, cand, 1, 100) != CompactionLatencyMs(DefaultSeed, cand, 1, 100) {
			diffSession = cand
			break
		}
	}
	if diffSession == "" {
		t.Fatal("failed to find session ID distinguishing seed 0 from DefaultSeed")
	}

	seeds := []int64{0, -1, -99999, DefaultSeed}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			mgr, err := NewManager(ManagerConfig{
				SessionID: diffSession,
				Policy: CompactionPolicy{
					HighWatermarkTokens: 30,
					LowWatermarkTokens:  20,
					MinRecentTurns:      1,
				},
				Seed: seed,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := mgr.SetPinnedPrefix("Sys.", nil); err != nil {
				t.Fatal(err)
			}
			if err := mgr.AppendTurn("tool", strings.Repeat("t", 160)); err != nil {
				t.Fatal(err)
			}
			if err := mgr.AppendTurn("user", "ok"); err != nil {
				t.Fatal(err)
			}
			rec, err := mgr.CompactIfNeeded()
			if err != nil {
				t.Fatalf("CompactIfNeeded: %v", err)
			}
			if rec == nil {
				t.Fatal("expected compaction")
			}
			want := CompactionLatencyMs(seed, diffSession, rec.TurnIndex, rec.TokensBefore)
			if rec.CompactionLatencyMs != want {
				t.Fatalf("CompactionLatencyMs = %d, want %d for seed %d", rec.CompactionLatencyMs, want, seed)
			}
			if seed == 0 {
				defaultLatency := CompactionLatencyMs(DefaultSeed, diffSession, rec.TurnIndex, rec.TokensBefore)
				if rec.CompactionLatencyMs == defaultLatency {
					t.Fatalf("seed 0 produced DefaultSeed latency %d", defaultLatency)
				}
			}
		})
	}
}

func TestManagerCompactionNeverIncreasesTokens(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "short-entries",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 12,
			LowWatermarkTokens:  8,
			MinRecentTurns:      1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Pinned prefix = 1 token.
	if err := mgr.SetPinnedPrefix("Sys.", nil); err != nil {
		t.Fatal(err)
	}

	// Append 12 short entries (1 token each -> total 13 > HighWatermark 12).
	// A compact reference string is >= 6 tokens, larger than every 1-token entry.
	shortContents := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		role := "user"
		if i%2 == 0 {
			role = "tool"
		}
		content := fmt.Sprintf("t%02d", i) // 3 bytes = 1 token
		shortContents = append(shortContents, content)
		if err := mgr.AppendTurn(role, content); err != nil {
			t.Fatal(err)
		}
	}

	rec, err := mgr.CompactIfNeeded()
	if err != nil {
		t.Fatalf("CompactIfNeeded: %v", err)
	}
	if rec == nil {
		t.Fatal("expected compaction")
	}
	if rec.TokensAfter > rec.TokensBefore {
		t.Fatalf("compaction increased tokens: before=%d after=%d", rec.TokensBefore, rec.TokensAfter)
	}
	if rec.TokensAfter > 8 {
		t.Fatalf("TokensAfter = %d, want <= 8", rec.TokensAfter)
	}
	if len(rec.EvictedRefIDs) == 0 {
		t.Fatal("expected evicted RefIDs to be recorded")
	}

	prompt, err := mgr.Assemble()
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if prompt.EstimatedTokens > 8 {
		t.Fatalf("EstimatedTokens = %d, want <= 8", prompt.EstimatedTokens)
	}
	// None of the active window messages should have been replaced with a larger [ref:...] entry.
	for _, msg := range prompt.Messages {
		if strings.HasPrefix(msg.Content, "[ref:") {
			t.Fatalf("short entry was replaced with larger compact ref: %q", msg.Content)
		}
	}
	// Every evicted RefID must be losslessly retrievable from the ArtifactStore.
	for _, refID := range rec.EvictedRefIDs {
		raw, err := mgr.Retrieve(refID)
		if err != nil {
			t.Fatalf("Retrieve(%s): %v", refID, err)
		}
		if len(raw) == 0 {
			t.Fatalf("Retrieve(%s) returned empty content", refID)
		}
	}
	// Verify every original turn is either still in window or retrievable.
	present := make(map[string]bool)
	for _, msg := range prompt.Messages {
		present[msg.Content] = true
	}
	for _, ref := range prompt.ArtifactRefs {
		raw, err := mgr.Retrieve(ref.RefID)
		if err != nil {
			t.Fatalf("Retrieve(%s): %v", ref.RefID, err)
		}
		present[raw] = true
	}
	for _, c := range shortContents {
		if !present[c] {
			t.Fatalf("short turn %q lost during compaction", c)
		}
	}
}

func TestManagerConstraintViolationAbortsCommit(t *testing.T) {
	ledger := telemetry.NewLedger()
	mgr, err := NewManager(ManagerConfig{
		SessionID: "abort-commit",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 60,
			LowWatermarkTokens:  30,
			MinRecentTurns:      1,
		},
		Ledger:         ledger,
		ActiveGoals:    []string{"Goal immutable."},
		OpenInvariants: []string{"Invariant immutable."},
	})
	if err != nil {
		t.Fatal(err)
	}
	const wantSys = "Pinned system prompt."
	wantConstraints := []Constraint{{ID: "INV-01", Text: "Never alter this constraint."}}
	if err := mgr.SetPinnedPrefix(wantSys, wantConstraints); err != nil {
		t.Fatal(err)
	}

	toolPayload := "Large tool output: " + strings.Repeat("x", 240)
	if err := mgr.AppendTurn("tool", toolPayload); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "recent turn"); err != nil {
		t.Fatal(err)
	}

	// Inject a constraint mutation during compaction.
	triggered := false
	mgr.onCompactTestHook = func(m *SessionManager) {
		if !triggered {
			triggered = true
			m.applyConstraintMutationForTest("INV-01", "alter", "TAMPERED CONSTRAINT")
		}
	}

	prompt, err := mgr.Assemble()
	if !errors.Is(err, ErrConstraintViolation) {
		t.Fatalf("Assemble error = %v, want ErrConstraintViolation", err)
	}
	if prompt.CompactionRecord == nil || prompt.CompactionRecord.ConstraintsRetained {
		t.Fatalf("expected CompactionRecord with ConstraintsRetained=false, got %+v", prompt.CompactionRecord)
	}
	// Commit must be aborted: window and artifact registry restored.
	if prompt.CompactionRecord.TokensAfter != prompt.CompactionRecord.TokensBefore {
		t.Fatalf("TokensAfter=%d != TokensBefore=%d after aborted commit",
			prompt.CompactionRecord.TokensAfter, prompt.CompactionRecord.TokensBefore)
	}
	if len(prompt.ArtifactRefs) != 0 {
		t.Fatalf("ArtifactRefs = %+v, want empty after aborted commit", prompt.ArtifactRefs)
	}
	// Pinned content must NOT be altered in Assemble output or manager state.
	if prompt.SystemPrompt != wantSys {
		t.Fatalf("SystemPrompt = %q, want %q", prompt.SystemPrompt, wantSys)
	}
	if len(prompt.Messages) == 0 || prompt.Messages[0].Content != wantConstraints[0].Text {
		t.Fatalf("Assemble returned altered pinned constraint: %+v", prompt.Messages)
	}
	foundOriginalTool := false
	for _, msg := range prompt.Messages {
		if msg.Content == toolPayload {
			foundOriginalTool = true
			break
		}
	}
	if !foundOriginalTool {
		t.Fatal("previous window was not restored on constraint violation")
	}
	if err := mgr.VerifyConstraints(); err != nil {
		t.Fatalf("VerifyConstraints failed after rollback: %v", err)
	}

	// Exactly one audit record with constraints_retained=false must be in the ledger.
	ledgerRecs, err := telemetry.ReadJSONL[CompactionRecord](ledger)
	if err != nil {
		t.Fatal(err)
	}
	if len(ledgerRecs) != 1 || ledgerRecs[0].ConstraintsRetained {
		t.Fatalf("ledger records = %+v, want 1 record with constraints_retained=false", ledgerRecs)
	}

	// External pinned mutation outside compaction (below watermark) must also not
	// return altered pinned content from Assemble.
	belowMgr, err := NewManager(ManagerConfig{
		SessionID: "external-alter",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 500,
			LowWatermarkTokens:  250,
			MinRecentTurns:      1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := belowMgr.SetPinnedPrefix(wantSys, wantConstraints); err != nil {
		t.Fatal(err)
	}
	belowMgr.pinned.constraints[0].Text = "EXTERNALLY TAMPERED"
	badPrompt, err := belowMgr.Assemble()
	if !errors.Is(err, ErrConstraintViolation) {
		t.Fatalf("Assemble with externally altered pinned = %v, want ErrConstraintViolation", err)
	}
	if badPrompt.SystemPrompt != "" || len(badPrompt.Messages) != 0 {
		t.Fatalf("Assemble returned content despite external pinned alteration: %+v", badPrompt)
	}
}

func TestManagerDefaultLedger(t *testing.T) {
	mgr, err := NewManager(ManagerConfig{
		SessionID: "default-ledger",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 40,
			LowWatermarkTokens:  20,
			MinRecentTurns:      1,
		},
		// Ledger intentionally omitted (nil).
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Sys.", nil); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("tool", strings.Repeat("d", 200)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "hi"); err != nil {
		t.Fatal(err)
	}

	rec, err := mgr.CompactIfNeeded()
	if err != nil {
		t.Fatalf("CompactIfNeeded: %v", err)
	}
	if rec == nil {
		t.Fatal("expected compaction")
	}

	rawJSON, err := mgr.ExportLedgerJSON()
	if err != nil {
		t.Fatalf("ExportLedgerJSON: %v", err)
	}
	var got []CompactionRecord
	if err := json.Unmarshal(rawJSON, &got); err != nil {
		t.Fatalf("unmarshal ExportLedgerJSON: %v", err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], *rec) {
		t.Fatalf("default ledger records = %+v, want [%+v]", got, *rec)
	}

	// Custom JSONLWriter without ExportJSON returns ErrInvalidInput.
	customMgr, err := NewManager(ManagerConfig{
		SessionID: "non-exportable",
		Policy:    CompactionPolicy{HighWatermarkTokens: 40, LowWatermarkTokens: 20, MinRecentTurns: 1},
		Ledger:    &failingJSONLWriter{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := customMgr.ExportLedgerJSON(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ExportLedgerJSON on non-exportable writer = %v, want ErrInvalidInput", err)
	}
}

type flakyJSONLWriter struct {
	mu       sync.Mutex
	ledger   telemetry.Ledger
	failNext []error
	calls    int
}

func (f *flakyJSONLWriter) AppendJSONL(rec any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.failNext) > 0 {
		err := f.failNext[0]
		f.failNext = f.failNext[1:]
		if err != nil {
			return err
		}
	}
	return f.ledger.AppendJSONL(rec)
}

func TestManagerLedgerRetryInOrderWithoutDuplicates(t *testing.T) {
	errDisk := errors.New("temporary ledger write error")
	backing := telemetry.NewLedger()
	fw := &flakyJSONLWriter{
		ledger:   backing,
		failNext: []error{errDisk, errDisk, errDisk, nil, errDisk},
	}

	mgr, err := NewManager(ManagerConfig{
		SessionID: "ledger-retry",
		Policy: CompactionPolicy{
			HighWatermarkTokens: 40,
			LowWatermarkTokens:  20,
			MinRecentTurns:      1,
		},
		Ledger: fw,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPinnedPrefix("Sys.", nil); err != nil {
		t.Fatal(err)
	}

	// Compaction #1: fails to write to ledger (consumes failNext[0] = errDisk).
	if err := mgr.AppendTurn("tool", strings.Repeat("a", 200)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "u1"); err != nil {
		t.Fatal(err)
	}
	rec1, err := mgr.CompactIfNeeded()
	if !errors.Is(err, errDisk) || rec1 == nil {
		t.Fatalf("compaction 1: rec=%+v err=%v, want non-nil rec and errDisk", rec1, err)
	}

	// Retry via CompactIfNeeded when no new compaction is needed (consumes failNext[1] = errDisk).
	recNil, err := mgr.CompactIfNeeded()
	if !errors.Is(err, errDisk) || recNil != nil {
		t.Fatalf("retry 1: rec=%+v err=%v, want nil rec and errDisk", recNil, err)
	}

	// Compaction #2 while ledger still fails (consumes failNext[2] = errDisk).
	if err := mgr.AppendTurn("tool", strings.Repeat("b", 200)); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AppendTurn("user", "u2"); err != nil {
		t.Fatal(err)
	}
	rec2, err := mgr.CompactIfNeeded()
	if !errors.Is(err, errDisk) || rec2 == nil {
		t.Fatalf("compaction 2: rec=%+v err=%v, want non-nil rec and errDisk", rec2, err)
	}

	// Partial flush via Assemble: rec1 succeeds (failNext[3]=nil), rec2 fails (failNext[4]=errDisk).
	if _, err := mgr.Assemble(); !errors.Is(err, errDisk) {
		t.Fatalf("partial flush Assemble error = %v, want errDisk", err)
	}
	gotPartial, err := telemetry.ReadJSONL[CompactionRecord](backing)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotPartial) != 1 || !reflect.DeepEqual(gotPartial[0], *rec1) {
		t.Fatalf("after partial flush ledger = %+v, want [rec1]", gotPartial)
	}

	// Next Assemble succeeds and flushes only rec2 (no duplicate rec1).
	if _, err := mgr.Assemble(); err != nil {
		t.Fatalf("final flush Assemble error = %v", err)
	}
	gotFinal, err := telemetry.ReadJSONL[CompactionRecord](backing)
	if err != nil {
		t.Fatal(err)
	}
	want := []CompactionRecord{*rec1, *rec2}
	if !reflect.DeepEqual(gotFinal, want) {
		t.Fatalf("final ledger = %+v, want %+v", gotFinal, want)
	}

	// Subsequent calls must not duplicate already-written records.
	if _, err := mgr.CompactIfNeeded(); err != nil {
		t.Fatalf("post-flush CompactIfNeeded: %v", err)
	}
	if _, err := mgr.Assemble(); err != nil {
		t.Fatalf("post-flush Assemble: %v", err)
	}
	gotAfter, err := telemetry.ReadJSONL[CompactionRecord](backing)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotAfter, want) {
		t.Fatalf("post-flush ledger = %+v, want %+v", gotAfter, want)
	}
}

func TestManagerRejectsCustomStoreWithSummarizer(t *testing.T) {
	store := NewArtifactStore()
	sum := func(kind, raw string, maxTokens int) (string, error) {
		return "custom", nil
	}

	_, err := NewManager(ManagerConfig{
		SessionID:  "ambiguous",
		Policy:     CompactionPolicy{HighWatermarkTokens: 100, LowWatermarkTokens: 50, MinRecentTurns: 1},
		Store:      store,
		Summarizer: sum,
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("NewManager(Store + Summarizer) = %v, want ErrInvalidInput", err)
	}

	// Store alone is valid.
	if _, err := NewManager(ManagerConfig{
		SessionID: "store-only",
		Policy:    CompactionPolicy{HighWatermarkTokens: 100, LowWatermarkTokens: 50, MinRecentTurns: 1},
		Store:     store,
	}); err != nil {
		t.Fatalf("NewManager(Store only) = %v, want nil", err)
	}

	// Summarizer alone is valid.
	if _, err := NewManager(ManagerConfig{
		SessionID:  "summarizer-only",
		Policy:     CompactionPolicy{HighWatermarkTokens: 100, LowWatermarkTokens: 50, MinRecentTurns: 1},
		Summarizer: sum,
	}); err != nil {
		t.Fatalf("NewManager(Summarizer only) = %v, want nil", err)
	}
}
