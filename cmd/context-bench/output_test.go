package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRejectReportAliases(t *testing.T) {
	for _, tc := range []struct {
		name, inputFlag, fixture string
		link                     func(string, string) error
	}{
		{name: "main fixture", inputFlag: "--fixtures", fixture: benchFixture},
		{name: "edge fixture", inputFlag: "--edge-fixtures", fixture: edgeFixture},
		{name: "invalid fixture", inputFlag: "--invalid-fixtures", fixture: invalidFixture},
		{name: "tiers", inputFlag: "--tiers", fixture: tiersFixture},
		{name: "hard link", inputFlag: "--fixtures", fixture: benchFixture, link: os.Link},
		{name: "symbolic link", inputFlag: "--fixtures", fixture: benchFixture, link: os.Symlink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			input := filepath.Join(dir, "input.json")
			original, err := os.ReadFile(tc.fixture)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(input, original, 0o600); err != nil {
				t.Fatal(err)
			}
			alias := input
			if tc.link != nil {
				alias = filepath.Join(dir, "alias.json")
				if err := tc.link(input, alias); err != nil {
					t.Skipf("filesystem link unavailable: %v", err)
				}
			}
			md := filepath.Join(dir, "report.md")
			assertReportPreflight(t, "aliases", tc.inputFlag, input, "--md", md, "--json", alias)
			for _, path := range []string{input, alias} {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, original) {
					t.Fatalf("input or alias changed: %v", err)
				}
			}
			assertReportAbsent(t, md)
		})
	}
}

func TestRejectAliasedReportDestinations(t *testing.T) {
	t.Run("same path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "report")
		assertReportPreflight(t, "aliases", "--md", path, "--json", path)
		assertReportAbsent(t, path)
	})
	t.Run("missing report under symlinked parent", func(t *testing.T) {
		dir := t.TempDir()
		parent := t.TempDir()
		link := filepath.Join(dir, "link")
		if err := os.Symlink(parent, link); err != nil {
			t.Skipf("directory symlink unavailable: %v", err)
		}
		md := filepath.Join(parent, "report")
		js := filepath.Join(link, "report")
		assertReportPreflight(t, "aliases", "--md", md, "--json", js)
		assertReportAbsent(t, md)
		assertReportAbsent(t, js)
	})
	t.Run("case-insensitive filesystem", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "PROBE")); errors.Is(err, os.ErrNotExist) {
			t.Skip("case-sensitive filesystem")
		} else if err != nil {
			t.Fatal(err)
		}
		md := filepath.Join(dir, "report")
		js := filepath.Join(dir, "REPORT")
		assertReportPreflight(t, "aliases", "--md", md, "--json", js)
		assertReportAbsent(t, md)
		assertReportAbsent(t, js)
	})
	for _, separator := range []string{"/", "\\"} {
		t.Run("trailing "+separator, func(t *testing.T) {
			dir := t.TempDir()
			md := filepath.Join(dir, "report.md")
			js := filepath.Join(dir, "report.json")
			assertReportPreflight(t, "path separator", "--md", md, "--json", js+separator)
			assertReportAbsent(t, md)
			assertReportAbsent(t, js)
		})
	}
}

func assertReportPreflight(t *testing.T, message string, args ...string) {
	t.Helper()
	flags := append([]string{"--fixtures", benchFixture, "--tiers", tiersFixture}, args...)
	code, stdout, stderr := runCLI(t, flags...)
	if code != 2 || stdout != "" || !strings.Contains(stderr, message) {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q, want preflight error containing %q", code, stdout, stderr, message)
	}
}

func assertReportAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("report should be absent: %s: %v", path, err)
	}
}

func TestReportDestinationRecheckRejectsChangedInput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	md := filepath.Join(dir, "report.md")
	js := filepath.Join(dir, "report.json")
	for _, path := range []string{input, js} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outputs := []destination{{path: md}, {path: js}}
	inputs := []string{input}
	recorded := identifyInputs(inputs)
	if err := checkDestinations(outputs, recorded); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(input, filepath.Join(dir, "original.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(js, input); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := recheckDestinations(outputs, inputs, recorded, nil); err == nil || !strings.Contains(err.Error(), "aliases") {
		t.Fatalf("recheck error = %v, want alias error", err)
	}
}

func TestReportDestinationRecheckProtectsOriginalInput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	original := filepath.Join(dir, "original.json")
	md := filepath.Join(dir, "report.md")
	js := filepath.Join(dir, "report.json")
	const originalData = "original input"
	if err := os.WriteFile(input, []byte(originalData), 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := []destination{{path: md}, {path: js}}
	inputs := []string{input}
	recorded := identifyInputs(inputs)
	if err := checkDestinations(outputs, recorded); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(input, original); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, []byte("replacement input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recheckDestinations(outputs, inputs, recorded, nil); err == nil || !strings.Contains(err.Error(), "changed since preflight") {
		t.Fatalf("recheck error = %v, want changed input error", err)
	}

	if err := os.Link(original, js); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := recheckDestinations(outputs, inputs, recorded, nil); err == nil || !strings.Contains(err.Error(), "aliases") {
		t.Fatalf("recheck error = %v, want original input alias error", err)
	}
	assertReportAbsent(t, md)
	got, err := os.ReadFile(original)
	if err != nil || string(got) != originalData {
		t.Fatalf("original input = %q, error = %v", got, err)
	}
}

func TestReportRejectsMissingIntermediateDirectory(t *testing.T) {
	dir := t.TempDir()
	sep := string(filepath.Separator)
	parent := dir + sep + "missing" + sep + ".." + sep
	if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Skipf("platform does not report a missing intermediate directory: %v", err)
	}
	code, stdout, stderr := runCLI(t, "--fixtures", benchFixture, "--tiers", tiersFixture, "--md", parent+"report.md")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "write report") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q, want report write error", code, stdout, stderr)
	}
	assertReportAbsent(t, filepath.Join(dir, "report.md"))
}

func TestReportRejectsDanglingLinkWithMissingIntermediateDirectory(t *testing.T) {
	dir := t.TempDir()
	sep := string(filepath.Separator)
	target := dir + sep + "missing" + sep + ".." + sep + "report.md"
	link := filepath.Join(dir, "report-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := os.Stat(link); !errors.Is(err, os.ErrNotExist) {
		t.Skipf("platform does not report a missing intermediate directory: %v", err)
	}
	code, stdout, stderr := runCLI(t, "--fixtures", benchFixture, "--tiers", tiersFixture, "--md", link)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "write report") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q, want report write error", code, stdout, stderr)
	}
	if strings.Contains(stderr, dir) {
		t.Fatalf("report write error includes an absolute path: %q", stderr)
	}
	assertReportAbsent(t, filepath.Join(dir, "report.md"))
}

func TestReportWritesToDevNull(t *testing.T) {
	device, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("null device unavailable: %v", err)
	}
	if err := device.Close(); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI(t, "--fixtures", benchFixture, "--tiers", tiersFixture, "--md", os.DevNull)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q, want successful file output", code, stdout, stderr)
	}
}

func TestReportDestinationRecheckProtectsLoadedInput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	original := filepath.Join(dir, "original.json")
	replacement := filepath.Join(dir, "replacement.json")
	md := filepath.Join(dir, "report.md")
	const replacementData = "loaded input"
	if err := os.WriteFile(input, []byte("original input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, []byte(replacementData), 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := []destination{{path: md}, {path: replacement}}
	inputs := []string{input}
	recorded := identifyInputs(inputs)
	if err := checkDestinations(outputs, recorded); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(input, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, input); err != nil {
		t.Fatal(err)
	}
	data, loaded, err := readInput(input)
	if err != nil || string(data) != replacementData {
		t.Fatalf("read input = %q, error = %v", data, err)
	}
	if err := os.Rename(input, replacement); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, input); err != nil {
		t.Fatal(err)
	}

	if err := recheckDestinations(outputs, inputs, recorded, []pathIdentity{loaded}); err == nil || !strings.Contains(err.Error(), "aliases") {
		t.Fatalf("recheck error = %v, want loaded input alias error", err)
	}
}
