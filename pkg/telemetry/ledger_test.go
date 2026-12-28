package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

type auditFixture struct {
	SessionID           string   `json:"session_id"`
	TurnIndex           int      `json:"turn_index"`
	EvictedRefIDs       []string `json:"evicted_ref_ids"`
	TokensBefore        int64    `json:"tokens_before"`
	TokensAfter         int64    `json:"tokens_after"`
	PrefixCacheHitRatio float64  `json:"prefix_cache_hit_ratio"`
	ConstraintsRetained bool     `json:"constraints_retained"`
	CompactionLatencyMs int64    `json:"compaction_latency_ms"`
}

type writeOnlyLedger struct{ Ledger }

func TestMemoryLedger(t *testing.T) {
	l := NewLedger()
	assertExport(t, l, `[]`)
	rec := auditFixture{"sample", 2, []string{"artifact"}, 16, 8, 0.5, true, 3}
	want := rec
	want.EvictedRefIDs = []string{"artifact"}
	var writer JSONLWriter = l
	if err := writer.AppendJSONL(rec); err != nil {
		t.Fatal(err)
	}
	rec.EvictedRefIDs[0] = "changed"
	for i := 0; i < 2; i++ {
		got, err := ReadJSONL[auditFixture](l)
		if err != nil || !reflect.DeepEqual(got, []auditFixture{want}) {
			t.Fatalf("read = %#v, %v; want %#v", got, err, want)
		}
		got[0].EvictedRefIDs[0] = "changed"
	}
	expected := `[{"session_id":"sample","turn_index":2,"evicted_ref_ids":["artifact"],"tokens_before":16,"tokens_after":8,"prefix_cache_hit_ratio":0.5,"constraints_retained":true,"compaction_latency_ms":3}]`
	assertExport(t, l, expected)
	raw, err := ReadJSONL[json.RawMessage](l)
	if err != nil || len(raw) != 1 {
		t.Fatalf("raw read = %s, %v", raw, err)
	}
	raw[0][0] = '['
	exported, err := l.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	exported[0] = '{'
	assertExport(t, l, expected)

	if _, err := ReadJSONL[int](l); err == nil {
		t.Fatal("expected incompatible decode error")
	}
	for _, invalid := range []Ledger{nil, (*ledger)(nil), writeOnlyLedger{l}} {
		if _, err := ReadJSONL[json.RawMessage](invalid); err == nil {
			t.Fatal("expected unsupported reader error")
		}
	}
}

func assertExport(t *testing.T, l Ledger, want string) {
	t.Helper()
	got, err := l.ExportJSON()
	if err != nil || string(got) != want {
		t.Fatalf("ExportJSON = %s, %v; want %s", got, err, want)
	}
}

func openTestLedger(t *testing.T, path string) Ledger {
	t.Helper()
	l, err := NewFileLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestFileLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l := openTestLedger(t, path)
	assertExport(t, l, `[]`)
	if err := l.AppendJSONL(json.RawMessage(`  {"step":1}  `)); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, path)
	assertExport(t, l, `[{"step":1}]`)
	if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); err != nil {
		t.Fatal(err)
	}
	assertExport(t, openTestLedger(t, path), `[{"step":1},{"step":2}]`)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "{\"step\":1}\n{\"step\":2}\n" {
		t.Fatalf("file = %q, %v", got, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := l.AppendJSONL(json.RawMessage(`{"step":3}`)); err == nil {
		t.Fatal("expected append to fail after file removal")
	}
	assertExport(t, l, `[{"step":1},{"step":2}]`)
}

func TestFileLedgerAppendFailure(t *testing.T) {
	injected := errors.New("injected I/O failure")
	for _, tc := range []struct {
		name  string
		write func(*os.File, []byte) (int, error)
		close func(*os.File) error
		want  error
	}{
		{
			name: "partial write with error",
			write: func(f *os.File, data []byte) (int, error) {
				n, err := f.Write(data[:len(data)-2])
				return n, errors.Join(err, injected)
			},
			want: injected,
		},
		{
			name: "short write",
			write: func(f *os.File, data []byte) (int, error) {
				return f.Write(data[:len(data)-2])
			},
			want: io.ErrShortWrite,
		},
		{
			name: "close error",
			close: func(f *os.File) error {
				return errors.Join(f.Close(), injected)
			},
			want: injected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "ledger.jsonl")
			const original = " \t{\"step\":1} \r\n"
			const originalExport = "[ \t{\"step\":1} \r]"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			l := openTestLedger(t, path)
			originalFile, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer originalFile.Close()
			before, err := originalFile.Stat()
			if err != nil {
				t.Fatal(err)
			}
			write, close := writeLedgerFile, closeLedgerFile
			t.Cleanup(func() {
				writeLedgerFile, closeLedgerFile = write, close
			})
			if tc.write != nil {
				writeLedgerFile = tc.write
			}
			if tc.close != nil {
				closeLedgerFile = tc.close
			}
			err = l.AppendJSONL(json.RawMessage(`{"step":2}`))
			if !errors.Is(err, tc.want) {
				t.Fatalf("append error = %v, want %v", err, tc.want)
			}

			got, err := os.ReadFile(path)
			if err != nil || string(got) != original {
				t.Fatalf("file = %q, %v; want %q", got, err, original)
			}
			current, err := os.Stat(path)
			if err != nil || !os.SameFile(before, current) {
				t.Fatalf("failed append changed original file identity: %v", err)
			}
			inodeData, err := io.ReadAll(originalFile)
			if err != nil || string(inodeData) != original {
				t.Fatalf("original inode = %q, %v; want %q", inodeData, err, original)
			}
			assertExport(t, l, originalExport)
			assertExport(t, openTestLedger(t, path), originalExport)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("directory entries = %v, %v; want only the ledger", entries, err)
			}

			writeLedgerFile, closeLedgerFile = write, close
			if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); err != nil {
				t.Fatal(err)
			}
			const retried = "[ \t{\"step\":1} \r,{\"step\":2}]"
			assertExport(t, l, retried)
			assertExport(t, openTestLedger(t, path), retried)
		})
	}
}

func TestFileLedgerPreservesOwnershipAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l := openTestLedger(t, path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("new file permissions = %o, want 600", info.Mode().Perm())
	}
	if err := os.Chmod(path, 0640|os.ModeSetuid|os.ModeSetgid|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.AppendJSONL(json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if ownership(before) != ownership(info) {
		t.Fatalf("append changed ownership from %+v to %+v", ownership(before), ownership(info))
	}
	if info.Mode() != before.Mode() {
		t.Fatalf("append changed mode from %v to %v", before.Mode(), info.Mode())
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("appended file permissions = %o, want 640", info.Mode().Perm())
	}
}

func TestFileLedgerRejectsReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	l := openTestLedger(t, path)
	if err := l.AppendJSONL(json.RawMessage(`{"step":1}`)); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(dir, "replacement.jsonl")
	const external = "{\"step\":9}\n"
	if err := os.WriteFile(replacement, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); err == nil {
		t.Fatal("expected append to fail after file replacement")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != external {
		t.Fatalf("file = %q, %v; want %q", got, err, external)
	}
	assertExport(t, l, `[{"step":1}]`)
}

func TestFileLedgerRejectsReplacementDuringStaging(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	l := openTestLedger(t, path)
	replacement := filepath.Join(dir, "replacement.jsonl")
	const external = "{\"step\":9}\n"
	if err := os.WriteFile(replacement, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	close := closeLedgerFile
	t.Cleanup(func() { closeLedgerFile = close })
	closeLedgerFile = func(f *os.File) error {
		if err := close(f); err != nil {
			return err
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	if err := l.AppendJSONL(json.RawMessage(`{"step":1}`)); err == nil {
		t.Fatal("expected append to fail after file replacement during staging")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != external {
		t.Fatalf("file = %q, %v; want %q", got, err, external)
	}
	assertExport(t, l, `[]`)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("directory entries = %v, %v; want only the ledger", entries, err)
	}
}

func TestFileLedgerRejectsMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	for _, content := range []string{"{}\n[1]\n", "{\n", "{}\nnull\n", "{}\n\n", "{}"} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewFileLedger(path); err == nil {
			t.Errorf("accepted malformed file %q", content)
		}
	}

	content := " \t{\"step\":1} \r\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	assertExport(t, openTestLedger(t, path), "[ \t{\"step\":1} \r]")
}

func TestLedgerRejectsInvalidRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l := openTestLedger(t, path)
	for _, rec := range []any{nil, []int{1}, "text", 42, true, make(chan int), json.RawMessage("{")} {
		if err := l.AppendJSONL(rec); err == nil {
			t.Errorf("accepted invalid append %T", rec)
		}
	}
	for _, rec := range []RoutingRecord{
		{InputTokens: -1}, {CachedTokens: -1}, {OutputTokens: -1},
		{InputTokens: 1, CachedTokens: 2}, {CostMicroUSD: -1}, {LatencyMs: -1},
	} {
		if err := l.RecordRouting(rec); err != ErrInvalidInput {
			t.Errorf("RecordRouting(%+v) = %v, want ErrInvalidInput", rec, err)
		}
		ptr := &rec
		var wrapped any = &ptr
		for _, value := range []any{rec, &rec, &ptr, &wrapped} {
			if err := l.AppendJSONL(value); err != ErrInvalidInput {
				t.Errorf("AppendJSONL(%T, %+v) = %v, want ErrInvalidInput", value, rec, err)
			}
		}
	}
	for _, rec := range []TokenUsage{
		{InputTokens: -1}, {CachedTokens: -1}, {OutputTokens: -1},
		{InputTokens: 1, CachedTokens: 2},
	} {
		ptr := &rec
		var wrapped any = &ptr
		for _, value := range []any{rec, &rec, &ptr, &wrapped} {
			if err := l.AppendJSONL(value); err != ErrInvalidInput {
				t.Errorf("AppendJSONL(%T, %+v) = %v, want ErrInvalidInput", value, rec, err)
			}
		}
	}
	var nilRouting *RoutingRecord
	var nilUsage *TokenUsage
	for _, value := range []any{nilRouting, nilUsage, &nilRouting, &nilUsage} {
		if err := l.AppendJSONL(value); err != ErrInvalidInput {
			t.Errorf("AppendJSONL(%T) = %v, want ErrInvalidInput", value, err)
		}
	}
	assertExport(t, l, `[]`)
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 0 {
		t.Fatalf("file after rejected records = %q, %v", data, err)
	}

	routing := RoutingRecord{InputTokens: 5, CachedTokens: 2, OutputTokens: 1}
	usage := TokenUsage{InputTokens: 5, CachedTokens: 2, OutputTokens: 1}
	routingPtr, usagePtr := &routing, &usage
	type otherRecord RoutingRecord
	for _, rec := range []any{
		routing, &routing, &routingPtr, usage, &usage, &usagePtr,
		otherRecord{InputTokens: -1},
		map[string]int{"input_tokens": -1},
		json.RawMessage(`{"input_tokens":-1}`),
	} {
		if err := l.AppendJSONL(rec); err != nil {
			t.Fatalf("AppendJSONL(%T) = %v, want success", rec, err)
		}
	}
}

func TestConcurrentLedgers(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		stressLedger(t, NewLedger(), "")
	})
	t.Run("file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ledger.jsonl")
		stressLedger(t, openTestLedger(t, path), path)
	})
}

func stressLedger(t *testing.T, l Ledger, path string) {
	t.Helper()
	const workers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := l.AppendJSONL(map[string]string{"request_id": fmt.Sprintf("generic-%d", i)}); err != nil {
				t.Error(err)
			}
			if err := l.RecordRouting(RoutingRecord{RequestID: fmt.Sprintf("routing-%d", i), SelectedTier: TierFast}); err != nil {
				t.Error(err)
			}
			if _, err := ReadJSONL[json.RawMessage](l); err != nil {
				t.Error(err)
			}
			data, err := l.ExportJSON()
			if err != nil || !json.Valid(data) {
				t.Errorf("invalid concurrent export %s, %v", data, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	records, err := ReadJSONL[json.RawMessage](l)
	if err != nil || len(records) != 2*workers {
		t.Fatalf("read %d records, %v; want %d", len(records), err, 2*workers)
	}
	counts := make(map[string]int)
	for _, record := range records {
		var id struct {
			RequestID string `json:"request_id"`
		}
		if !isJSONObject(record) {
			t.Fatalf("invalid JSON object %q", record)
		}
		if err := json.Unmarshal(record, &id); err != nil {
			t.Fatal(err)
		}
		counts[id.RequestID]++
	}
	for i := 0; i < workers; i++ {
		for _, prefix := range []string{"generic", "routing"} {
			id := fmt.Sprintf("%s-%d", prefix, i)
			if counts[id] != 1 {
				t.Errorf("record %q occurred %d times", id, counts[id])
			}
		}
	}

	want := append([]byte{'['}, bytes.Join(rawBytes(records), []byte{','})...)
	want = append(want, ']')
	assertExport(t, l, string(want))
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(data, []byte{'\n'})
		if len(lines) != len(records)+1 || len(lines[len(lines)-1]) != 0 {
			t.Fatalf("unexpected file line count or terminator")
		}
		for i, record := range records {
			if !isJSONObject(lines[i]) || !bytes.Equal(lines[i], record) {
				t.Fatalf("file line %d disagrees with ledger", i+1)
			}
		}
		assertExport(t, openTestLedger(t, path), string(want))
	}
}

func rawBytes(records []json.RawMessage) [][]byte {
	lines := make([][]byte, len(records))
	for i, record := range records {
		lines[i] = record
	}
	return lines
}
