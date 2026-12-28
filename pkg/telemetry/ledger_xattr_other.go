//go:build !linux

package telemetry

// Extended attributes are only copied on Linux.
func copyLedgerXattrs(_, _ string) error { return nil }
