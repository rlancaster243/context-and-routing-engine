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
)

// JSONLWriter appends JSON objects as individual lines.
type JSONLWriter interface {
	// AppendJSONL accepts any value that marshals to a JSON object.
	// It also validates RoutingRecord and TokenUsage values and pointers.
	AppendJSONL(rec any) error
}

// Ledger stores telemetry records and supports concurrent operations.
type Ledger interface {
	JSONLWriter
	// RecordRouting validates and appends one routing record.
	RecordRouting(rec RoutingRecord) error
	// ExportJSON returns an array of all records in write order.
	ExportJSON() ([]byte, error)
}

type ledger struct {
	mu       sync.Mutex
	lines    [][]byte
	path     string
	fileInfo os.FileInfo
}

var (
	_ Ledger      = (*ledger)(nil)
	_ JSONLWriter = (*ledger)(nil)
)

// NewLedger creates an empty in-memory ledger.
func NewLedger() Ledger {
	return &ledger{}
}

// NewFileLedger opens or creates a ledger and loads its JSON object lines.
// Lines may have surrounding JSON whitespace and must end in a newline.
// Use one ledger instance per file and coordinate any external changes with it.
// An append fails if the file is missing or a replacement is detected.
func NewFileLedger(path string) (Ledger, error) {
	if path == "" {
		return nil, ErrInvalidInput
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	data, readErr := io.ReadAll(file)
	if err := errors.Join(readErr, statErr, file.Close()); err != nil {
		return nil, err
	}
	l := &ledger{path: path, fileInfo: info}
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 || !isJSONObject(data[:end]) {
			return nil, fmt.Errorf("telemetry: line %d: %w", len(l.lines)+1, ErrInvalidInput)
		}
		l.lines = append(l.lines, data[:end+1:end+1])
		data = data[end+1:]
	}
	return l, nil
}

func isJSONObject(data []byte) bool {
	data = bytes.TrimLeft(data, " \t\r\n")
	return len(data) != 0 && data[0] == '{' && json.Valid(data)
}

func validRecord(rec any) bool {
	value := reflect.ValueOf(rec)
	seen := make(map[reflect.Value]struct{})
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return true
		}
		if _, ok := seen[value]; ok {
			return true // Let json.Marshal report the cycle.
		}
		seen[value] = struct{}{}
		value = value.Elem()
	}
	if !value.IsValid() {
		return true
	}
	switch v := value.Interface().(type) {
	case RoutingRecord:
		return validUsage(v.InputTokens, v.CachedTokens, v.OutputTokens) &&
			v.CostMicroUSD >= 0 && v.LatencyMs >= 0
	case TokenUsage:
		return validUsage(v.InputTokens, v.CachedTokens, v.OutputTokens)
	default:
		return true
	}
}

func (l *ledger) AppendJSONL(rec any) error {
	if !validRecord(rec) {
		return ErrInvalidInput
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("telemetry: marshal record: %w", err)
	}
	if !isJSONObject(data) {
		return ErrInvalidInput
	}
	line := append(data, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path != "" {
		if err := l.appendFileLine(line); err != nil {
			return err
		}
	}
	l.lines = append(l.lines, line)
	return nil
}

// These operations can be replaced by tests to simulate append failures.
var (
	writeLedgerFile = (*os.File).Write
	closeLedgerFile = (*os.File).Close
)

const ledgerModeBits = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

func (l *ledger) checkedFile() (os.FileInfo, error) {
	// Rename replaces the directory entry itself, so it must be a regular file.
	current, err := os.Lstat(l.path)
	if err != nil {
		return nil, err
	}
	if !current.Mode().IsRegular() || !os.SameFile(l.fileInfo, current) ||
		l.fileInfo.Size() != current.Size() || !l.fileInfo.ModTime().Equal(current.ModTime()) {
		return nil, errors.New("telemetry: ledger file changed since it was loaded or written")
	}
	return current, nil
}

func (l *ledger) appendFileLine(line []byte) (err error) {
	original, err := l.checkedFile()
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(filepath.Dir(l.path), ".ledger-*")
	if err != nil {
		return err
	}
	stagedPath := staged.Name()
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(stagedPath))
		}
	}()

	next, stageErr := l.stageFile(staged, original, line)
	if err := errors.Join(stageErr, closeLedgerFile(staged)); err != nil {
		return err
	}
	current, err := l.checkedFile()
	if err != nil {
		return err
	}
	if current.Mode() != original.Mode() || ownership(current) != ownership(original) {
		return errors.New("telemetry: ledger access metadata changed during staging")
	}
	if err := os.Rename(stagedPath, l.path); err != nil {
		return err
	}
	l.fileInfo = next
	return nil
}

func (l *ledger) stageFile(staged *os.File, original os.FileInfo, line []byte) (os.FileInfo, error) {
	data := append(bytes.Join(l.lines, nil), line...)
	n, err := writeLedgerFile(staged, data)
	if err != nil {
		return nil, err
	}
	if n != len(data) {
		return nil, io.ErrShortWrite
	}

	info, err := staged.Stat()
	if err != nil {
		return nil, err
	}
	owner := ownership(original)
	if owner.uid == -1 || owner.gid == -1 {
		return nil, errors.New("telemetry: file ownership preservation is unsupported")
	}
	if ownership(info) != owner {
		if err := os.Chown(staged.Name(), owner.uid, owner.gid); err != nil {
			return nil, err
		}
	}
	// Set the mode after writing and changing ownership, which may clear set-ID bits.
	if err := staged.Chmod(original.Mode() & ledgerModeBits); err != nil {
		return nil, err
	}
	if err := copyLedgerXattrs(l.path, staged.Name()); err != nil {
		return nil, err
	}
	if err := staged.Sync(); err != nil {
		return nil, err
	}
	info, err = staged.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode() != original.Mode() || ownership(info) != owner {
		return nil, errors.New("telemetry: staged ledger access metadata does not match original")
	}
	return info, nil
}

func (l *ledger) RecordRouting(rec RoutingRecord) error {
	return l.AppendJSONL(rec)
}

func (l *ledger) ExportJSON() ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	data := []byte{'['}
	for i, line := range l.lines {
		if i != 0 {
			data = append(data, ',')
		}
		data = append(data, line[:len(line)-1]...)
	}
	return append(data, ']'), nil
}

type lineReader interface {
	readLines() ([][]byte, error)
}

func (l *ledger) readLines() ([][]byte, error) {
	if l == nil {
		return nil, ErrInvalidInput
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := make([][]byte, len(l.lines))
	for i, line := range l.lines {
		lines[i] = bytes.Clone(line)
	}
	return lines, nil
}

// ReadJSONL decodes a snapshot of the ledger in write order into values of type T.
// Use json.RawMessage to read a ledger containing different record shapes.
func ReadJSONL[T any](l Ledger) ([]T, error) {
	reader, ok := l.(lineReader)
	if !ok {
		return nil, ErrInvalidInput
	}
	lines, err := reader.readLines()
	if err != nil {
		return nil, err
	}
	records := make([]T, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal(line, &records[i]); err != nil {
			return nil, fmt.Errorf("telemetry: decode line %d: %w", i+1, err)
		}
	}
	return records, nil
}
