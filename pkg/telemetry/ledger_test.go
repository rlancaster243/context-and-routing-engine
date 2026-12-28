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
	"runtime"
	"sync"
	"syscall"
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
	if err := l.AppendJSONL(json.RawMessage(`{"step":3}`)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("append after removal = %v, want file not found", err)
	}
	assertExport(t, l, `[{"step":1},{"step":2}]`)
}

func TestFileLedgerAppendRollback(t *testing.T) {
	injected := errors.New("injected I/O failure")
	for _, tc := range []struct {
		name     string
		write    func(*os.File, []byte) (int, error)
		sync     func(*os.File) error
		truncate func(*os.File, int64) error
		want     error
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
			name: "sync error",
			sync: func(*os.File) error { return injected },
			want: injected,
		},
		{
			name: "reopen after truncate failure",
			sync: func(*os.File) error { return injected },
			truncate: func(*os.File, int64) error {
				return os.ErrPermission
			},
			want: injected,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.jsonl")
			const original = " \t{\"step\":1} \r\n"
			const originalExport = "[ \t{\"step\":1} \r]"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			l := openTestLedger(t, path)
			write, syncFile, closeFile := writeLedgerFile, syncLedgerFile, closeLedgerFile
			truncate := truncateLedgerFile
			t.Cleanup(func() {
				writeLedgerFile, syncLedgerFile, closeLedgerFile = write, syncFile, closeFile
				truncateLedgerFile = truncate
			})
			if tc.truncate != nil {
				truncateLedgerFile = tc.truncate
			}
			if tc.write != nil {
				writeLedgerFile = tc.write
			}
			if tc.sync != nil {
				syncLedgerFile = tc.sync
			}
			var closedFile *os.File
			closeLedgerFile = func(f *os.File) error {
				closedFile = f
				return closeFile(f)
			}

			record := json.RawMessage(`{"step":2}`)
			if err := l.AppendJSONL(record); !errors.Is(err, tc.want) {
				t.Fatalf("append error = %v, want %v", err, tc.want)
			}
			if closedFile == nil {
				t.Fatal("append did not close the file")
			}
			if err := closedFile.Close(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("close after rollback = %v, want closed file error", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != original {
				t.Fatalf("file after rollback = %q, %v; want %q", got, err, original)
			}
			assertExport(t, l, originalExport)
			assertExport(t, openTestLedger(t, path), originalExport)

			writeLedgerFile, syncLedgerFile, closeLedgerFile = write, syncFile, closeFile
			truncateLedgerFile = truncate
			if err := l.AppendJSONL(record); err != nil {
				t.Fatal(err)
			}
			const retried = "[ \t{\"step\":1} \r,{\"step\":2}]"
			assertExport(t, l, retried)
			assertExport(t, openTestLedger(t, path), retried)
		})
	}
}

func TestFileLedgerAppendCloseError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	const original = "{\"step\":1}\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	l := openTestLedger(t, path)
	injected := errors.New("injected close failure")
	closeFile := closeLedgerFile
	t.Cleanup(func() { closeLedgerFile = closeFile })
	closeLedgerFile = func(f *os.File) error {
		return errors.Join(closeFile(f), injected)
	}
	record := json.RawMessage(`{"step":2}`)
	if err := l.AppendJSONL(record); !errors.Is(err, injected) {
		t.Fatalf("append error = %v, want %v", err, injected)
	}
	assertExport(t, l, `[{"step":1}]`)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatalf("file after rollback = %q, %v; want %q", got, err, original)
	}

	closeLedgerFile = closeFile
	if err := l.AppendJSONL(record); err != nil {
		t.Fatal(err)
	}
	assertExport(t, l, `[{"step":1},{"step":2}]`)
	assertExport(t, openTestLedger(t, path), `[{"step":1},{"step":2}]`)
}

func createTestSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		const privilegeNotHeld = syscall.Errno(1314)
		if errors.Is(err, os.ErrPermission) || errors.Is(err, errors.ErrUnsupported) ||
			(runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld)) {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestFileLedgerFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.jsonl")
	path := filepath.Join(dir, "ledger.jsonl")
	if err := os.WriteFile(target, []byte("{\"step\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	createTestSymlink(t, filepath.Base(target), path)
	l := openTestLedger(t, path)
	assertExport(t, l, `[{"step":1}]`)
	if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(path); err != nil || link != filepath.Base(target) {
		t.Fatalf("symlink target = %q, %v; want %q", link, err, filepath.Base(target))
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "{\"step\":1}\n{\"step\":2}\n" {
		t.Fatalf("target = %q, %v", got, err)
	}
	assertExport(t, l, `[{"step":1},{"step":2}]`)
}

func TestFileLedgerCreatesMissingSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.jsonl")
	path := filepath.Join(dir, "ledger.jsonl")
	createTestSymlink(t, filepath.Base(target), path)

	l := openTestLedger(t, path)
	if got, err := os.ReadFile(target); err != nil || len(got) != 0 {
		t.Fatalf("new target = %q, %v; want an empty file", got, err)
	}
	if err := l.AppendJSONL(json.RawMessage(`{"step":1}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "{\"step\":1}\n" {
		t.Fatalf("target = %q, %v", got, err)
	}
	if link, err := os.Readlink(path); err != nil || link != filepath.Base(target) {
		t.Fatalf("symlink target = %q, %v; want %q", link, err, filepath.Base(target))
	}
}

func TestFileLedgerFollowsSymlinkBeforeParent(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "nested", "other")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	resolved := filepath.Join(dir, "nested", "ledger.jsonl")
	cleaned := filepath.Join(dir, "ledger.jsonl")
	const resolvedLine = "{\"step\":1}\n"
	const cleanedLine = "{\"step\":9}\n"
	if err := os.WriteFile(resolved, []byte(resolvedLine), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cleaned, []byte(cleanedLine), 0600); err != nil {
		t.Fatal(err)
	}
	createTestSymlink(t, other, filepath.Join(dir, "link"))
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})

	path := "link/../ledger.jsonl"
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	target, untouched, untouchedLine := resolved, cleaned, cleanedLine
	switch string(original) {
	case resolvedLine:
	case cleanedLine:
		// Windows may normalize the path before following the directory symlink.
		if runtime.GOOS != "windows" {
			t.Fatal("fixture resolved to the lexically cleaned path")
		}
		target, untouched, untouchedLine = cleaned, resolved, resolvedLine
	default:
		t.Fatalf("unexpected content at the OS-resolved path: %q", original)
	}
	l := openTestLedger(t, path)
	assertExport(t, l, "["+string(bytes.TrimSpace(original))+"]")
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); err != nil {
		t.Fatal(err)
	}
	const appended = "{\"step\":2}\n"
	if got, err := os.ReadFile(target); err != nil || string(got) != string(original)+appended {
		t.Fatalf("target = %q, %v", got, err)
	}
	if got, err := os.ReadFile(untouched); err != nil || string(got) != untouchedLine {
		t.Fatalf("other ledger = %q, %v", got, err)
	}
}

func TestFileLedgerRejectsReadOnlyAppend(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can bypass file permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	const original = "{\"step\":1}\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	l := openTestLedger(t, path)
	if err := l.AppendJSONL(json.RawMessage(`{"step":2}`)); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("append error = %v, want permission error", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0444 {
		t.Fatalf("file permissions = %o, want 444", info.Mode().Perm())
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != original {
		t.Fatalf("read-only file = %q, %v; want %q", got, err, original)
	}
	assertExport(t, l, `[{"step":1}]`)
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
