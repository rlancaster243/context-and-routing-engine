package ctxengine

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func fixtureDir(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "testdata", "ctxengine")
}

// TestFixturesSHA256SUMS verifies every merged fixture file against
// testdata/ctxengine/SHA256SUMS without modifying any fixture.
func TestFixturesSHA256SUMS(t *testing.T) {
	dir := fixtureDir(t)
	sumBytes, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatalf("read SHA256SUMS: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(sumBytes)), "\n")
	if len(lines) == 0 {
		t.Fatal("empty SHA256SUMS")
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("unexpected SHA256SUMS line: %q", line)
		}
		wantHash, name := fields[0], fields[1]
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		gotHash := sha256Hex(string(data))
		if gotHash != wantHash {
			t.Errorf("fixture %s SHA-256 mismatch: got %s, want %s", name, gotHash, wantHash)
		}
	}
}

type fixtureFile struct {
	Seed      int64            `json:"seed"`
	Synthetic bool             `json:"synthetic"`
	Sessions  []fixtureSession `json:"sessions"`
}

type fixtureSession struct {
	SessionID        string                   `json:"session_id"`
	SystemPrompt     string                   `json:"SystemPrompt"`
	Constraints      []Constraint             `json:"constraints"`
	ActiveGoals      []string                 `json:"active_goals"`
	OpenInvariants   []string                 `json:"open_invariants"`
	CompactionPolicy CompactionPolicy         `json:"CompactionPolicy"`
	Routing          fixtureRouting           `json:"routing"`
	Turns            []fixtureTurn            `json:"turns"`
	Mutation         *fixtureMutation         `json:"mutation"`
	Expected         fixtureExpected          `json:"expected"`
	Projection       *fixtureProjection       `json:"projection"`
	RepeatedArtifact *fixtureRepeatedArtifact `json:"repeated_artifact"`
	MissingRefID     string                   `json:"missing_ref_id"`
	InvalidInput     *fixtureInvalidInput     `json:"invalid_input"`
}

type fixtureRouting struct {
	ID              string `json:"ID"`
	Difficulty      string `json:"Difficulty"`
	Risk            string `json:"Risk"`
	MaxCostMicroUSD int64  `json:"MaxCostMicroUSD"`
	MaxOutputTokens int64  `json:"MaxOutputTokens"`
}

type fixtureTurn struct {
	TurnIndex int    `json:"turn_index"`
	Role      string `json:"Role"`
	Content   string `json:"Content"`
	Kind      string `json:"kind"`
}

type fixtureMutation struct {
	ConstraintID    string `json:"constraint_id"`
	Action          string `json:"action"`
	ReplacementText string `json:"replacement_text"`
}

type fixtureExpected struct {
	Status              string  `json:"status"`
	MinCompactions      *int    `json:"min_compactions"`
	ConstraintsRetained *bool   `json:"ConstraintsRetained"`
	Error               *string `json:"error"`
	ExitCode            *int    `json:"exit_code"`
}

type fixtureProjection struct {
	PinnedTokens     int64   `json:"pinned_tokens"`
	HighWatermark    int64   `json:"high_watermark"`
	LowWatermark     int64   `json:"low_watermark"`
	CumulativeTokens []int64 `json:"cumulative_tokens"`
}

type fixtureRepeatedArtifact struct {
	TurnIndices []int  `json:"turn_indices"`
	SHA256      string `json:"sha256"`
	RefID       string `json:"ref_id"`
}

type fixtureInvalidInput struct {
	Target string `json:"target"`
	Raw    string `json:"raw"`
}

type artifactFixtureFile struct {
	Seed      int64             `json:"seed"`
	Synthetic bool              `json:"synthetic"`
	Cases     []artifactFixture `json:"cases"`
}

type artifactFixture struct {
	CaseID             string       `json:"case_id"`
	Operation          string       `json:"operation"`
	Kind               string       `json:"kind"`
	Content            string       `json:"content"`
	StoredContent      *string      `json:"stored_content"`
	Reference          ArtifactRef  `json:"reference"`
	PreloadedReference *ArtifactRef `json:"preloaded_reference"`
	InjectedTestState  bool         `json:"injected_test_state"`
	ExpectedError      *string      `json:"expected_error"`
	ExpectedExitCode   int          `json:"expected_exit_code"`
}

func loadSessionFixtureFile(t *testing.T, name string) fixtureFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtureDir(t), name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var ff fixtureFile
	if err := json.Unmarshal(data, &ff); err != nil {
		t.Fatalf("unmarshal %s: %v", name, err)
	}
	if !ff.Synthetic {
		t.Fatalf("%s must be marked synthetic=true", name)
	}
	return ff
}

func TestFixturesArtifacts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(fixtureDir(t), "artifacts.json"))
	if err != nil {
		t.Fatalf("read artifacts.json: %v", err)
	}
	var af artifactFixtureFile
	if err := json.Unmarshal(data, &af); err != nil {
		t.Fatalf("unmarshal artifacts.json: %v", err)
	}
	if len(af.Cases) == 0 {
		t.Fatal("no artifact fixture cases")
	}

	for _, tc := range af.Cases {
		t.Run(tc.CaseID, func(t *testing.T) {
			store := NewArtifactStore()

			if tc.StoredContent != nil {
				if tc.InjectedTestState && tc.PreloadedReference != nil {
					store.injectEntry(*tc.PreloadedReference, *tc.StoredContent)
				} else if *tc.StoredContent != tc.Content {
					// Corrupted stored bytes under the canonical reference.
					store.injectEntry(tc.Reference, *tc.StoredContent)
				} else {
					if _, err := store.Put(tc.Kind, *tc.StoredContent); err != nil {
						t.Fatalf("preload Put: %v", err)
					}
				}
			}

			var opErr error
			switch tc.Operation {
			case "Put":
				var ref ArtifactRef
				ref, opErr = store.Put(tc.Kind, tc.Content)
				if opErr == nil {
					if ref.RefID != tc.Reference.RefID || ref.SHA256 != tc.Reference.SHA256 ||
						ref.Kind != tc.Reference.Kind || ref.OriginalTokens != tc.Reference.OriginalTokens {
						t.Fatalf("Put ref = %+v, want RefID=%s SHA256=%s Kind=%s OriginalTokens=%d",
							ref, tc.Reference.RefID, tc.Reference.SHA256, tc.Reference.Kind, tc.Reference.OriginalTokens)
					}
				}
			case "Get":
				var got string
				got, opErr = store.Get(tc.Reference.RefID)
				if opErr == nil && got != tc.Content {
					t.Fatalf("Get(%s) = %q, want %q", tc.Reference.RefID, got, tc.Content)
				}
			default:
				t.Fatalf("unknown operation %q", tc.Operation)
			}

			if tc.ExpectedError == nil {
				if opErr != nil {
					t.Fatalf("unexpected error: %v", opErr)
				}
				return
			}
			switch *tc.ExpectedError {
			case "ErrArtifactCorrupt":
				if !errors.Is(opErr, ErrArtifactCorrupt) {
					t.Fatalf("error = %v, want ErrArtifactCorrupt", opErr)
				}
			case "ErrArtifactCollision":
				if !errors.Is(opErr, ErrArtifactCollision) {
					t.Fatalf("error = %v, want ErrArtifactCollision", opErr)
				}
			default:
				t.Fatalf("unhandled expected_error %q", *tc.ExpectedError)
			}
		})
	}
}

func TestFixturesBenchmark(t *testing.T) {
	ff := loadSessionFixtureFile(t, "benchmark.json")
	for _, sess := range ff.Sessions {
		t.Run(sess.SessionID, func(t *testing.T) {
			ledger := telemetry.NewLedger()
			mgr, err := NewManager(ManagerConfig{
				SessionID:      sess.SessionID,
				Policy:         sess.CompactionPolicy,
				Ledger:         ledger,
				Seed:           ff.Seed,
				ActiveGoals:    sess.ActiveGoals,
				OpenInvariants: sess.OpenInvariants,
			})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			if err := mgr.SetPinnedPrefix(sess.SystemPrompt, sess.Constraints); err != nil {
				t.Fatalf("SetPinnedPrefix: %v", err)
			}

			for _, turn := range sess.Turns {
				if err := mgr.AppendTurnWithKind(turn.Role, turn.Content, turn.Kind); err != nil {
					t.Fatalf("AppendTurn %d: %v", turn.TurnIndex, err)
				}
				prompt, err := mgr.Assemble()
				if err != nil {
					t.Fatalf("Assemble at turn %d: %v", turn.TurnIndex, err)
				}
				if prompt.SystemPrompt != sess.SystemPrompt {
					t.Fatalf("turn %d: SystemPrompt altered", turn.TurnIndex)
				}
				// Verify EstimatedTokens matches sum of EstimateTokens over SystemPrompt + Messages.
				wantEst := telemetry.EstimateTokens(prompt.SystemPrompt)
				for _, m := range prompt.Messages {
					wantEst += telemetry.EstimateTokens(m.Content)
				}
				if prompt.EstimatedTokens != wantEst {
					t.Fatalf("turn %d: EstimatedTokens = %d, want %d", turn.TurnIndex, prompt.EstimatedTokens, wantEst)
				}
				if err := mgr.VerifyConstraints(); err != nil {
					t.Fatalf("turn %d: VerifyConstraints: %v", turn.TurnIndex, err)
				}
			}

			metrics := mgr.Metrics()
			if sess.Expected.MinCompactions != nil && metrics.CompactionCount < *sess.Expected.MinCompactions {
				t.Errorf("CompactionCount = %d, want >= %d", metrics.CompactionCount, *sess.Expected.MinCompactions)
			}
			if sess.Expected.ConstraintsRetained != nil && *sess.Expected.ConstraintsRetained {
				if metrics.ConstraintRetention != 1.0 {
					t.Errorf("ConstraintRetention = %v, want 1.0", metrics.ConstraintRetention)
				}
			}

			// Verify repeated artifact produces identical ref_id and lossless retrieval.
			if sess.RepeatedArtifact != nil {
				got, err := mgr.Retrieve(sess.RepeatedArtifact.RefID)
				if err != nil {
					t.Fatalf("Retrieve repeated artifact %s: %v", sess.RepeatedArtifact.RefID, err)
				}
				if sha256Hex(got) != sess.RepeatedArtifact.SHA256 {
					t.Fatalf("repeated artifact hash mismatch")
				}
			}

			// Verify ledger has one record per compaction.
			recs, err := telemetry.ReadJSONL[CompactionRecord](ledger)
			if err != nil {
				t.Fatalf("ReadJSONL: %v", err)
			}
			if len(recs) != metrics.CompactionCount {
				t.Fatalf("ledger records = %d, CompactionCount = %d", len(recs), metrics.CompactionCount)
			}
		})
	}
}

func TestFixturesEdgeCases(t *testing.T) {
	ff := loadSessionFixtureFile(t, "edge-cases.json")
	for _, sess := range ff.Sessions {
		t.Run(sess.SessionID, func(t *testing.T) {
			ledger := telemetry.NewLedger()
			mgr, err := NewManager(ManagerConfig{
				SessionID:      sess.SessionID,
				Policy:         sess.CompactionPolicy,
				Ledger:         ledger,
				Seed:           ff.Seed,
				ActiveGoals:    sess.ActiveGoals,
				OpenInvariants: sess.OpenInvariants,
			})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			if err := mgr.SetPinnedPrefix(sess.SystemPrompt, sess.Constraints); err != nil {
				t.Fatalf("SetPinnedPrefix: %v", err)
			}

			if sess.Projection != nil {
				if got := mgr.pinned.tokens(); got != sess.Projection.PinnedTokens {
					t.Fatalf("pinned_tokens = %d, want %d", got, sess.Projection.PinnedTokens)
				}
			}

			if sess.Mutation != nil {
				mut := *sess.Mutation
				applied := false
				mgr.onCompactTestHook = func(m *SessionManager) {
					if !applied {
						applied = true
						m.applyConstraintMutationForTest(mut.ConstraintID, mut.Action, mut.ReplacementText)
					}
				}
			}

			var sawErr error
			for i, turn := range sess.Turns {
				if err := mgr.AppendTurnWithKind(turn.Role, turn.Content, turn.Kind); err != nil {
					t.Fatalf("AppendTurn %d: %v", turn.TurnIndex, err)
				}
				if sess.Projection != nil && i < len(sess.Projection.CumulativeTokens) {
					// Check projected tokens before compaction on the first pass (while uncompacted).
					if mgr.Metrics().CompactionCount == 0 {
						gotProj := mgr.projectedTokensLocked()
						if gotProj != sess.Projection.CumulativeTokens[i] {
							t.Fatalf("turn %d projected_tokens = %d, want %d", i, gotProj, sess.Projection.CumulativeTokens[i])
						}
					}
				}
				_, err := mgr.Assemble()
				if err != nil && sawErr == nil {
					sawErr = err
				}
			}

			switch sess.SessionID {
			case "edge-watermark-boundary":
				if mgr.Metrics().CompactionCount < 1 {
					t.Fatalf("expected >= 1 compaction, got %d", mgr.Metrics().CompactionCount)
				}
				if sawErr != nil {
					t.Fatalf("unexpected error: %v", sawErr)
				}
			case "edge-watermark-equal", "edge-watermark-below":
				if mgr.Metrics().CompactionCount != 0 {
					t.Fatalf("expected 0 compactions, got %d", mgr.Metrics().CompactionCount)
				}
				if sawErr != nil {
					t.Fatalf("unexpected error: %v", sawErr)
				}
			case "edge-pinned-over-low":
				if err := mgr.VerifyConstraints(); err != nil {
					t.Fatalf("pinned prefix must remain intact: %v", err)
				}
			case "edge-retention-drop", "edge-retention-alter":
				if !errors.Is(sawErr, ErrConstraintViolation) {
					t.Fatalf("error = %v, want ErrConstraintViolation", sawErr)
				}
				recs := mgr.CompactionRecords()
				if len(recs) == 0 || recs[0].ConstraintsRetained {
					t.Fatalf("expected compaction record with ConstraintsRetained=false, got %+v", recs)
				}
			case "edge-encoding":
				if mgr.Metrics().CompactionCount != 0 || sawErr != nil {
					t.Fatalf("edge-encoding: compactions=%d err=%v", mgr.Metrics().CompactionCount, sawErr)
				}
				prompt, err := mgr.Assemble()
				if err != nil {
					t.Fatal(err)
				}
				// Verify NFC vs NFD byte lengths and empty/whitespace preservation.
				// Pinned messages: 2 constraints + 1 goal + 1 invariant = 4 messages.
				windowMsgs := prompt.Messages[4:]
				if len(windowMsgs) != 6 {
					t.Fatalf("window messages = %d, want 6", len(windowMsgs))
				}
				if windowMsgs[0].Content != "" || telemetry.EstimateTokens(windowMsgs[0].Content) != 0 {
					t.Fatalf("turn 0 empty content not preserved")
				}
				if windowMsgs[1].Content != "   leading and trailing whitespace   " {
					t.Fatalf("turn 1 whitespace altered: %q", windowMsgs[1].Content)
				}
				if len(windowMsgs[2].Content) != 21 || len(windowMsgs[3].Content) != 25 {
					t.Fatalf("NFC/NFD byte lengths = %d/%d, want 21/25", len(windowMsgs[2].Content), len(windowMsgs[3].Content))
				}
			case "edge-routing-limit":
				if err := mgr.VerifyConstraints(); err != nil {
					t.Fatalf("VerifyConstraints: %v", err)
				}
				prompt, err := mgr.Assemble()
				if err != nil {
					t.Fatal(err)
				}
				// Verify prompt token cost exceeds MaxCostMicroUSD = 1 at any non-trivial price.
				cost, err := telemetry.CalculateCostMicroUSD(
					telemetry.TokenUsage{InputTokens: prompt.EstimatedTokens, OutputTokens: sess.Routing.MaxOutputTokens},
					telemetry.TierPrice{InputMicroUSDPerMillion: 1_000_000, OutputMicroUSDPerMillion: 1_000_000},
				)
				if err != nil {
					t.Fatal(err)
				}
				if cost <= sess.Routing.MaxCostMicroUSD {
					t.Fatalf("expected cost %d > MaxCostMicroUSD %d", cost, sess.Routing.MaxCostMicroUSD)
				}
			}
		})
	}
}

func TestFixturesInvalid(t *testing.T) {
	ff := loadSessionFixtureFile(t, "invalid.json")
	for _, sess := range ff.Sessions {
		t.Run(sess.SessionID, func(t *testing.T) {
			switch sess.SessionID {
			case "invalid-negative-high-watermark",
				"invalid-negative-low-watermark",
				"invalid-low-above-high",
				"invalid-negative-min-recent":
				_, err := NewManager(ManagerConfig{
					SessionID: sess.SessionID,
					Policy:    sess.CompactionPolicy,
				})
				if !errors.Is(err, ErrInvalidInput) {
					t.Fatalf("NewManager error = %v, want ErrInvalidInput", err)
				}

			case "invalid-negative-max-cost":
				if sess.Routing.MaxCostMicroUSD >= 0 {
					t.Fatalf("expected negative MaxCostMicroUSD in fixture")
				}
				if _, err := telemetry.AddMicroUSD(sess.Routing.MaxCostMicroUSD, 0); !errors.Is(err, telemetry.ErrInvalidInput) {
					t.Fatalf("AddMicroUSD(%d, 0) = %v, want telemetry.ErrInvalidInput", sess.Routing.MaxCostMicroUSD, err)
				}

			case "invalid-negative-max-output":
				if sess.Routing.MaxOutputTokens >= 0 {
					t.Fatalf("expected negative MaxOutputTokens in fixture")
				}
				if _, err := telemetry.TotalTokens(telemetry.TokenUsage{OutputTokens: sess.Routing.MaxOutputTokens}); !errors.Is(err, telemetry.ErrInvalidInput) {
					t.Fatalf("TotalTokens error = %v, want telemetry.ErrInvalidInput", err)
				}

			case "invalid-unknown-artifact-kind":
				mgr, err := NewManager(ManagerConfig{
					SessionID: sess.SessionID,
					Policy:    sess.CompactionPolicy,
				})
				if err != nil {
					t.Fatal(err)
				}
				var kindErr error
				for _, turn := range sess.Turns {
					if err := mgr.AppendTurnWithKind(turn.Role, turn.Content, turn.Kind); err != nil {
						kindErr = err
					}
				}
				if !errors.Is(kindErr, ErrInvalidInput) {
					t.Fatalf("unknown kind error = %v, want ErrInvalidInput", kindErr)
				}

			case "invalid-malformed-json":
				if sess.InvalidInput == nil || sess.InvalidInput.Target != "document" {
					t.Fatalf("expected invalid_input target=document")
				}
				var doc any
				if err := json.Unmarshal([]byte(sess.InvalidInput.Raw), &doc); err == nil {
					t.Fatalf("expected malformed JSON unmarshal error")
				}

			case "invalid-combined-lost-constraint-corrupt-artifact":
				mgr, err := NewManager(ManagerConfig{
					SessionID:      sess.SessionID,
					Policy:         sess.CompactionPolicy,
					ActiveGoals:    sess.ActiveGoals,
					OpenInvariants: sess.OpenInvariants,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := mgr.SetPinnedPrefix(sess.SystemPrompt, sess.Constraints); err != nil {
					t.Fatal(err)
				}
				if sess.Mutation != nil {
					mut := *sess.Mutation
					mgr.onCompactTestHook = func(m *SessionManager) {
						m.applyConstraintMutationForTest(mut.ConstraintID, mut.Action, mut.ReplacementText)
					}
				}
				var constraintErr error
				for _, turn := range sess.Turns {
					if err := mgr.AppendTurnWithKind(turn.Role, turn.Content, turn.Kind); err != nil {
						t.Fatal(err)
					}
					if _, err := mgr.Assemble(); err != nil && constraintErr == nil {
						constraintErr = err
					}
				}
				if !errors.Is(constraintErr, ErrConstraintViolation) {
					t.Fatalf("expected ErrConstraintViolation, got %v", constraintErr)
				}
				_, retrieveErr := mgr.Retrieve(sess.MissingRefID)
				if !errors.Is(retrieveErr, ErrArtifactCorrupt) {
					t.Fatalf("Retrieve(%s) = %v, want ErrArtifactCorrupt", sess.MissingRefID, retrieveErr)
				}

			default:
				t.Fatalf("unhandled invalid fixture session %q", sess.SessionID)
			}
		})
	}
}

func TestFixturesCompactionRecordsJSONL(t *testing.T) {
	f, err := os.Open(filepath.Join(fixtureDir(t), "compaction-records.jsonl"))
	if err != nil {
		t.Fatalf("open compaction-records.jsonl: %v", err)
	}
	defer f.Close()

	memLedger := telemetry.NewLedger()
	fileLedger, err := telemetry.NewFileLedger(filepath.Join(t.TempDir(), "records.jsonl"))
	if err != nil {
		t.Fatalf("NewFileLedger: %v", err)
	}

	var want []CompactionRecord
	scanner := bufio.NewScanner(f)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec CompactionRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d unmarshal: %v", lineNum, err)
		}
		// Verify deterministic compaction latency formula matches fixture.
		gotLatency := CompactionLatencyMs(DefaultSeed, rec.SessionID, rec.TurnIndex, rec.TokensBefore)
		if gotLatency != rec.CompactionLatencyMs {
			t.Errorf("line %d (%s turn %d): CompactionLatencyMs = %d, want %d",
				lineNum, rec.SessionID, rec.TurnIndex, gotLatency, rec.CompactionLatencyMs)
		}
		if err := RecordCompaction(memLedger, rec); err != nil {
			t.Fatalf("line %d RecordCompaction(mem): %v", lineNum, err)
		}
		if err := RecordCompaction(fileLedger, rec); err != nil {
			t.Fatalf("line %d RecordCompaction(file): %v", lineNum, err)
		}
		want = append(want, rec)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan compaction-records.jsonl: %v", err)
	}
	if len(want) != 6 {
		t.Fatalf("loaded %d records, want 6", len(want))
	}

	gotMem, err := telemetry.ReadJSONL[CompactionRecord](memLedger)
	if err != nil {
		t.Fatalf("ReadJSONL(mem): %v", err)
	}
	if !reflect.DeepEqual(gotMem, want) {
		t.Fatalf("mem ledger mismatch:\ngot:  %+v\nwant: %+v", gotMem, want)
	}

	gotFile, err := telemetry.ReadJSONL[CompactionRecord](fileLedger)
	if err != nil {
		t.Fatalf("ReadJSONL(file): %v", err)
	}
	if !reflect.DeepEqual(gotFile, want) {
		t.Fatalf("file ledger mismatch:\ngot:  %+v\nwant: %+v", gotFile, want)
	}
}
