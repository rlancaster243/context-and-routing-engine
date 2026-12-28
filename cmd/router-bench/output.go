package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

type destination struct {
	path, format string
	identity     pathIdentity
}

type pathIdentity struct {
	path    string
	info    os.FileInfo
	missing bool
}

func checkDestinations(outputs []destination, inputs []string) error {
	var seen []pathIdentity
	for _, path := range inputs {
		seen = append(seen, identifyPath(path))
	}
	for i := range outputs {
		output := &outputs[i]
		if output.path == "" {
			continue
		}
		if strings.HasSuffix(output.path, "/") || strings.HasSuffix(output.path, "\\") {
			return fmt.Errorf("output %q ends with a path separator", output.path)
		}
		current := identifyPath(output.path)
		for _, other := range seen {
			aliases, err := current.aliases(other)
			if err != nil {
				return fmt.Errorf("check output %q: %w", output.path, err)
			}
			if aliases {
				return fmt.Errorf("output %q aliases an input or another output", output.path)
			}
		}
		// On Windows SameFile can load the identity lazily. Capture it now.
		if current.info != nil && !os.SameFile(current.info, current.info) {
			return fmt.Errorf("check output %q: cannot determine file identity", output.path)
		}
		output.identity = current
		seen = append(seen, current)
	}
	return nil
}

func identifyPath(path string) pathIdentity {
	info, statErr := os.Stat(path)
	resolved, err := resolveDestination(path, 0)
	if err != nil {
		// The loader or writer diagnoses inaccessible or unresolvable paths.
		resolved, _ = filepath.Abs(path)
	}
	return pathIdentity{path: resolved, info: info, missing: err == nil && errors.Is(statErr, os.ErrNotExist)}
}

func (p pathIdentity) aliases(other pathIdentity) (bool, error) {
	if p.info != nil && other.info != nil {
		return os.SameFile(p.info, other.info), nil
	}
	if p.path == "" || other.path == "" {
		return false, nil
	}
	if p.path == other.path {
		return true, nil
	}
	// Only probe names that can be resolved and are absent. Leave errors
	// for unusable destinations to their individual writes.
	if !p.missing || !other.missing {
		return false, nil
	}

	parent := filepath.Dir(p.path)
	left, leftErr := os.Stat(parent)
	right, rightErr := os.Stat(filepath.Dir(other.path))
	if leftErr != nil || rightErr != nil || !left.IsDir() || !os.SameFile(left, right) {
		return false, nil
	}

	// Probe the names on the destination filesystem without creating either output.
	probe, err := os.MkdirTemp(parent, ".router-bench-")
	if err != nil {
		return false, err
	}
	aliases, err := probeNames(probe, filepath.Base(p.path), filepath.Base(other.path))
	return aliases, errors.Join(err, os.RemoveAll(probe))
}

func probeNames(dir, first, second string) (bool, error) {
	if err := os.WriteFile(filepath.Join(dir, first), nil, 0600); err != nil {
		return false, err
	}
	_, err := os.Stat(filepath.Join(dir, second))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Resolve missing suffixes too, including links to a destination yet to be created.
func resolveDestination(path string, links int) (string, error) {
	if links > 255 {
		return "", fmt.Errorf("too many symbolic links")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return filepath.Abs(resolved)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	target, linkErr := os.Readlink(path)
	if linkErr == nil {
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		return resolveDestination(target, links+1)
	}
	dir, base := filepath.Split(strings.TrimRight(path, string(filepath.Separator)))
	if dir == "" {
		dir = "."
	}
	if base == "" || dir == path {
		return "", err
	}
	parent, err := resolveDestination(dir, links)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, base), nil
}

func (output destination) open() (*os.File, error) {
	expected := output.identity
	changed := fmt.Errorf("destination changed since preflight")
	if expected.missing {
		resolved, err := resolveDestination(output.path, 0)
		if err != nil {
			return nil, err
		}
		if resolved != expected.path {
			return nil, changed
		}
		return os.OpenFile(resolved, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	}
	if expected.info == nil || !expected.info.Mode().IsRegular() {
		return nil, fmt.Errorf("destination is inaccessible or is not a regular file")
	}
	file, err := os.OpenFile(output.path, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil {
		if !os.SameFile(expected.info, info) {
			err = changed
		} else {
			err = file.Truncate(0)
		}
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (output destination) write(report benchmarkReport) error {
	file, err := output.open()
	if err == nil {
		err = errors.Join(writeReport(file, output.format, report), file.Close())
	}
	if err != nil {
		return fmt.Errorf("write %s report %q: %w", output.format, output.path, err)
	}
	return nil
}

func writeReport(w io.Writer, format string, report benchmarkReport) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	var md strings.Builder
	fmt.Fprintf(&md, "# Router benchmark\n\nSeed: %d · Minimum router success rate: %s · Exit code: %d\n", report.Seed, rate(&report.MinSuccessRate), report.ExitCode)
	md.WriteString("\n## Overall\n")
	writeMetrics(&md, report.Router, report.Baseline)
	for _, s := range report.Scenarios {
		fmt.Fprintf(&md, "\n## %s\n\nExit code: %d\n", markdownText(s.ID), s.ExitCode)
		if s.Error != "" {
			fmt.Fprintf(&md, "\nError: %s\n", s.Error)
		}
		writeMetrics(&md, s.Router.Metrics, s.Baseline.Metrics)
		writeEngine(&md, "Router", s.Router)
		writeEngine(&md, "Always-frontier", s.Baseline)
	}
	_, err := io.WriteString(w, md.String())
	return err
}

func writeMetrics(w *strings.Builder, router, baseline metrics) {
	fmt.Fprint(w, "\n| Metric | Router | Always-frontier |\n| --- | ---: | ---: |\n")
	fmt.Fprintf(w, "| Requests | %d | %d |\n", router.RequestCount, baseline.RequestCount)
	fmt.Fprintf(w, "| Successful requests | %d | %d |\n", router.SuccessCount, baseline.SuccessCount)
	fmt.Fprintf(w, "| Total cost (microUSD) | %s | %s |\n", number(router.TotalCost), number(baseline.TotalCost))
	fmt.Fprintf(w, "| Cost per successful task (microUSD) | %s | %s |\n", number(router.CostPerSuccess), number(baseline.CostPerSuccess))
	fmt.Fprintf(w, "| Success rate | %s | %s |\n", rate(router.SuccessRate), rate(baseline.SuccessRate))
	fmt.Fprintf(w, "| p50 latency (ms) | %s | %s |\n", number(router.P50), number(baseline.P50))
	fmt.Fprintf(w, "| p95 latency (ms) | %s | %s |\n", number(router.P95), number(baseline.P95))
	fmt.Fprintf(w, "| Fallback rate | %s | %s |\n", rate(router.FallbackRate), rate(baseline.FallbackRate))
}

func writeEngine(w *strings.Builder, name string, result engineReport) {
	fmt.Fprintf(w, "\n### %s\n\nExit code: %d\n", name, result.ExitCode)
	if result.Error != "" {
		fmt.Fprintf(w, "\nError: %s\n", result.Error)
	}
	b := result.Budget
	if b == nil {
		w.WriteString("\nBudget snapshot: n/a\n")
	} else {
		fmt.Fprintf(w, "\nSettled: %d microUSD and %d tokens (%d input, %d cached, %d output). Reserved: %d microUSD and %d tokens across %d outstanding reservations.\n",
			b.SettledCost, b.SettledTokens, b.InputTokens, b.CachedTokens, b.OutputTokens,
			b.ReservedCost, b.ReservedTokens, b.Outstanding)
	}
	if len(result.Requests) == 0 {
		return
	}
	fmt.Fprint(w, "\n| Request | Selected tier | Fallback chain | Input | Cached | Output | Cost (microUSD) | Latency (ms) | Succeeded | Failure reason | Exit code |\n")
	fmt.Fprint(w, "| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | --- | --- | ---: |\n")
	for _, r := range result.Requests {
		chain := make([]string, 0, len(r.FallbackChain))
		for _, tier := range r.FallbackChain {
			chain = append(chain, markdownText(string(tier)))
		}
		fmt.Fprintf(w, "| %s | %s | %s | %d | %d | %d | %d | %d | %t | %s | %d |\n",
			markdownText(r.RequestID), markdownText(string(r.SelectedTier)), strings.Join(chain, " → "), r.InputTokens,
			r.CachedTokens, r.OutputTokens, r.CostMicroUSD, r.LatencyMs, r.Succeeded, r.FailureReason, r.ExitCode)
	}
}

var markdownEscaper = strings.NewReplacer("\\", "\\\\", "|", "\\|", "<", "&lt;", ">", "&gt;", "&", "&amp;", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "#", "\\#")

func markdownText(value string) string {
	var visible strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) {
			quoted := strconv.QuoteRuneToASCII(r)
			visible.WriteString(quoted[1 : len(quoted)-1])
		} else {
			visible.WriteRune(r)
		}
	}
	return markdownEscaper.Replace(visible.String())
}

func number(value *int64) string {
	if value == nil {
		return "n/a"
	}
	return fmt.Sprint(*value)
}

func rate(value *float64) string {
	if value == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.6g%%", *value*100)
}
