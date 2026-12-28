package telemetry

import (
	"bytes"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFileLedgerPreservesExtendedAttributes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l := openTestLedger(t, path)
	const name = "user.telemetry"
	want := []byte{0, 1, 2}
	if err := syscall.Setxattr(path, name, want, 0); err != nil {
		t.Skipf("filesystem rejected test attribute: %v", err)
	}
	if err := l.AppendJSONL(map[string]int{"step": 1}); err != nil {
		t.Fatal(err)
	}
	var buf [16]byte
	n, err := syscall.Getxattr(path, name, buf[:])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf[:n], want) {
		t.Fatalf("attribute = %v; want %v", buf[:n], want)
	}
}
