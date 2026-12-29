// Command context-bench is an offline, deterministic benchmark comparing raw
// and compacted session context. It is the only command that joins
// pkg/ctxengine and pkg/routing, through the boundary adapter in adapter.go.
//
// Exit codes: 0 pass, 1 threshold/budget/policy violation, 2 usage, invalid
// input, or I/O error (2 wins when both occur).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/rlancaster243/context-and-routing-engine/pkg/ctxengine"
)

const helpText = `context-bench: offline deterministic context compaction benchmark

Usage: context-bench [flags]

Flags (--flag and -flag are both accepted):
  --seed int64              deterministic seed (default 42)
  --fixtures path           main fixture file (default testdata/ctxengine/benchmark.json)
  --edge-fixtures path      optional extra fixture file (default: none)
  --invalid-fixtures path   optional extra fixture file (default: none)
  --tiers path              routing tiers (default testdata/routing/tiers.json)
  --md path                 write the Markdown report to path
  --json path               write the JSON report to path
  --format md|json          stdout format when neither --md nor --json is set (default md)
  -h, --help                show this help

Exit codes: 0 pass; 1 threshold, budget or policy violation; 2 usage, invalid input or I/O error.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	seed     int64
	fixtures string
	edge     string
	invalid  string
	tiers    string
	md       string
	json     string
	format   string
}

func parseFlags(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("context-bench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Int64Var(&o.seed, "seed", ctxengine.DefaultSeed, "")
	fs.StringVar(&o.fixtures, "fixtures", "testdata/ctxengine/benchmark.json", "")
	fs.StringVar(&o.edge, "edge-fixtures", "", "")
	fs.StringVar(&o.invalid, "invalid-fixtures", "", "")
	fs.StringVar(&o.tiers, "tiers", "testdata/routing/tiers.json", "")
	fs.StringVar(&o.md, "md", "", "")
	fs.StringVar(&o.json, "json", "", "")
	fs.StringVar(&o.format, "format", "md", "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.format != "md" && o.format != "json" {
		return o, fmt.Errorf("invalid --format %q (want md or json)", o.format)
	}
	return o, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parseFlags(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, helpText)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "context-bench: %v\nrun with --help for usage\n", err)
		return 2
	}

	paths := []string{o.fixtures}
	for _, p := range []string{o.edge, o.invalid} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	outputs := []destination{{path: o.md}, {path: o.json}}
	inputs := append([]string{o.tiers}, paths...)
	recorded := identifyInputs(inputs)
	if err := checkDestinations(outputs, recorded); err != nil {
		fmt.Fprintf(stderr, "context-bench: %v\n", err)
		return 2
	}

	tiers, tiersIdentity, err := loadTiers(o.tiers)
	if err != nil {
		fmt.Fprintf(stderr, "context-bench: %v\n", err)
		return 2
	}

	loaded := []pathIdentity{tiersIdentity}
	var names []string
	var sessions []sessionReport
	for _, p := range paths {
		doc, identity, err := loadFixtures(p)
		if err != nil {
			fmt.Fprintf(stderr, "context-bench: %v\n", err)
			return 2
		}
		loaded = append(loaded, identity)
		name := filepath.Base(p)
		names = append(names, name)
		for _, s := range doc.Sessions {
			sessions = append(sessions, runSession(name, s, o.seed, tiers))
		}
	}

	rep := buildReport(o.seed, names, filepath.Base(o.tiers), sessions)
	jsonBytes, err := renderJSON(rep)
	if err != nil {
		fmt.Fprintf(stderr, "context-bench: encode report: %v\n", err)
		return 2
	}
	mdBytes := renderMarkdown(rep)

	if err := recheckDestinations(outputs, inputs, recorded, loaded); err != nil {
		fmt.Fprintf(stderr, "context-bench: %v\n", err)
		return 2
	}

	code := rep.ExitCode
	if o.md == "" && o.json == "" {
		out := mdBytes
		if o.format == "json" {
			out = jsonBytes
		}
		if _, err := stdout.Write(out); err != nil {
			fmt.Fprintf(stderr, "context-bench: write stdout: %v\n", err)
			code = 2
		}
	}
	data := [][]byte{mdBytes, jsonBytes}
	for i, output := range outputs {
		if output.path == "" {
			continue
		}
		if err := output.write(data[i]); err != nil {
			fmt.Fprintf(stderr, "context-bench: write report %s: %s\n", displayPath(output.path), scrub(err, output.path))
			code = 2
		}
	}

	for _, s := range rep.Sessions {
		for _, e := range s.Errors {
			fmt.Fprintf(stderr, "context-bench: error: %s: %s\n", s.SessionID, e)
		}
		for _, v := range s.Violations {
			fmt.Fprintf(stderr, "context-bench: violation: %s: %s\n", s.SessionID, v)
		}
	}
	return code
}
