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
	fileSize int64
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
// An append fails if the file is missing or a replacement or size change is detected.
func NewFileLedger(path string) (Ledger, error) {
	if path == "" {
		return nil, ErrInvalidInput
	}
	if !filepath.IsAbs(path) {
		if filepath.VolumeName(path) != "" || os.IsPathSeparator(path[0]) {
			// Windows drive-relative and rooted paths need native volume resolution.
			var err error
			path, err = filepath.Abs(path)
			if err != nil {
				return nil, err
			}
		} else {
			dir, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			if !os.IsPathSeparator(dir[len(dir)-1]) {
				dir += string(os.PathSeparator)
			}
			// Preserve components whose meaning depends on symlink traversal.
			path = dir + path
		}
	}
	// Windows requests write access with O_CREATE, so open existing files read-only.
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		file, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			file, err = os.Open(path)
			if errors.Is(err, os.ErrNotExist) {
				// Follow a dangling symlink and create its target.
				file, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
				if errors.Is(err, os.ErrPermission) {
					// A read-only target may have appeared since the last open.
					file, err = os.Open(path)
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	data, readErr := io.ReadAll(file)
	if err := errors.Join(readErr, statErr, file.Close()); err != nil {
		return nil, err
	}
	l := &ledger{path: path, fileInfo: info, fileSize: info.Size()}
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
	writeLedgerFile    = (*os.File).Write
	syncLedgerFile     = (*os.File).Sync
	closeLedgerFile    = (*os.File).Close
	truncateLedgerFile = (*os.File).Truncate
)

func (l *ledger) appendFileLine(line []byte) error {
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return errors.Join(err, closeLedgerFile(f))
	}
	if !info.Mode().IsRegular() || !os.SameFile(l.fileInfo, info) || info.Size() != l.fileSize {
		err := errors.New("telemetry: ledger file changed since it was loaded or written")
		return errors.Join(err, closeLedgerFile(f))
	}
	origSize := info.Size()

	n, err := writeLedgerFile(f, line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = syncLedgerFile(f)
	}
	if err != nil {
		truncateErr := truncateLedgerFile(f, origSize)
		if truncateErr == nil {
			return errors.Join(err, f.Sync(), closeLedgerFile(f))
		}

		// Some platforms deny truncation on an append-only handle.
		closeErr := closeLedgerFile(f)
		rollbackErr := l.rollbackFileLine(info, origSize)
		if rollbackErr != nil {
			rollbackErr = errors.Join(truncateErr, rollbackErr)
		}
		return errors.Join(err, closeErr, rollbackErr)
	}
	if err := closeLedgerFile(f); err != nil {
		rollbackErr := l.rollbackFileLine(info, origSize)
		if rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return err
	}
	l.fileSize += int64(len(line))
	return nil
}

func (l *ledger) rollbackFileLine(original os.FileInfo, origSize int64) (err error) {
	f, err := os.OpenFile(l.path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(original, info) {
		return errors.New("telemetry: ledger file replaced before rollback")
	}
	if err := f.Truncate(origSize); err != nil {
		return err
	}
	return f.Sync()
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
