//go:build linux

package telemetry

import (
	"bytes"
	"errors"
	"strings"
	"syscall"
)

func ledgerXattrNames(path string) ([]string, error) {
	size, err := syscall.Listxattr(path, nil)
	if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
		return nil, nil
	}
	if err != nil || size == 0 {
		return nil, err
	}
	buf := make([]byte, size)
	n, err := syscall.Listxattr(path, buf)
	if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) {
		return nil, nil
	}
	if err != nil || n == 0 {
		return nil, err
	}
	return strings.Split(string(buf[:n-1]), "\x00"), nil
}

func ledgerXattr(path, name string) ([]byte, error) {
	size, err := syscall.Getxattr(path, name, nil)
	if err != nil || size == 0 {
		return nil, err
	}
	buf := make([]byte, size)
	n, err := syscall.Getxattr(path, name, buf)
	if err != nil {
		return nil, err
	}
	if n > len(buf) {
		return nil, syscall.ERANGE
	}
	return buf[:n], nil
}

func copyLedgerXattrs(source, target string) error {
	names, err := ledgerXattrNames(source)
	if err != nil {
		return err
	}
	stagedNames, err := ledgerXattrNames(target)
	if err != nil {
		return err
	}
	original := make(map[string]struct{}, len(names))
	for _, name := range names {
		original[name] = struct{}{}
	}
	// A new file can inherit access attributes from its parent directory.
	for _, name := range stagedNames {
		if _, ok := original[name]; !ok {
			if err := syscall.Removexattr(target, name); err != nil {
				return err
			}
		}
	}
	for _, name := range names {
		value, err := ledgerXattr(source, name)
		if err != nil {
			return err
		}
		existing, err := ledgerXattr(target, name)
		if err == nil && bytes.Equal(value, existing) {
			continue
		}
		if err != nil && !errors.Is(err, syscall.ENODATA) {
			return err
		}
		if err := syscall.Setxattr(target, name, value, 0); err != nil {
			return err
		}
	}
	return nil
}
