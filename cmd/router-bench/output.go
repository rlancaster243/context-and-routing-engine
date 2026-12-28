package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type destination struct {
	path, format string
}

type pathIdentity struct {
	path string
	info os.FileInfo
}

func checkDestinations(outputs []destination, inputs []string) error {
	var seen []pathIdentity
	for _, path := range inputs {
		seen = append(seen, identifyPath(path))
	}
	for _, output := range outputs {
		if output.path == "" {
			continue
		}
		current := identifyPath(output.path)
		for _, other := range seen {
			if current.aliases(other) {
				return fmt.Errorf("output %q aliases an input or another output", output.path)
			}
		}
		seen = append(seen, current)
	}
	return nil
}

func identifyPath(path string) pathIdentity {
	info, _ := os.Stat(path)
	resolved, err := resolveDestination(path, 0)
	if err != nil {
		// The loader or writer diagnoses inaccessible or unresolvable paths.
		resolved, _ = filepath.Abs(path)
	}
	return pathIdentity{path: resolved, info: info}
}

func (p pathIdentity) aliases(other pathIdentity) bool {
	if p.info != nil && other.info != nil {
		return os.SameFile(p.info, other.info)
	}
	if p.path == "" || other.path == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(p.path, other.path)
	}
	return p.path == other.path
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

func (output destination) write(report benchmarkReport) error {
	file, err := os.Create(output.path)
	if err != nil {
		return err
	}
	err = errors.Join(writeReport(file, output.format, report), file.Close())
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

var markdownEscaper = strings.NewReplacer("\\", "\\\\", "|", "\\|", "\r", " ", "\n", " ", "<", "&lt;", ">", "&gt;", "&", "&amp;", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "#", "\\#")

func markdownText(value string) string {
	return markdownEscaper.Replace(value)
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
