package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
)

func main() {
	// Let report writes surface broken pipes as I/O errors.
	signal.Ignore(syscall.SIGPIPE)
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	seed                                              int64
	fixtures, tiers, scenario, format, mdOut, jsonOut string
	minSuccess                                        float64
}

func run(args []string, stdout, stderr io.Writer) int {
	var opts options
	flags := flag.NewFlagSet("router-bench", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: router-bench [options]")
		fmt.Fprintln(stderr, "Compare tiered routing with an always-frontier baseline offline.")
		fmt.Fprintln(stderr, "Reports go to stdout unless output files are specified.")
		fmt.Fprintln(stderr, "Exit codes: 0 pass, 1 router or threshold failure, 2 invalid input or I/O error.")
		flags.PrintDefaults()
	}
	flags.Int64Var(&opts.seed, "seed", 42, "latency seed for both runs")
	flags.StringVar(&opts.fixtures, "fixtures", "testdata/routing/benchmark.json", "comma-separated fixture files in run order")
	flags.StringVar(&opts.tiers, "tiers", "testdata/routing/tiers.json", "tier configuration file")
	flags.StringVar(&opts.scenario, "scenario", "", "run only this scenario ID")
	flags.StringVar(&opts.format, "format", "md", "stdout report format (md or json)")
	flags.StringVar(&opts.mdOut, "md-out", "", "write Markdown report to this file")
	flags.StringVar(&opts.jsonOut, "json-out", "", "write JSON report to this file")
	flags.Float64Var(&opts.minSuccess, "min-success-rate", 0, "minimum overall router success rate (0 to 1)")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return routing.ExitCode(err)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "router-bench: %v\n", err)
		return routing.ExitCode(err)
	}
	if flags.NArg() != 0 {
		return fail(fmt.Errorf("unexpected argument %q", flags.Arg(0)))
	}
	if opts.format != "md" && opts.format != "json" {
		return fail(fmt.Errorf("invalid --format %q (want md or json)", opts.format))
	}
	if math.IsNaN(opts.minSuccess) || opts.minSuccess < 0 || opts.minSuccess > 1 {
		return fail(fmt.Errorf("--min-success-rate must be between 0 and 1"))
	}
	paths := strings.Split(opts.fixtures, ",")
	for _, path := range paths {
		if path == "" {
			return fail(fmt.Errorf("--fixtures contains an empty path"))
		}
	}
	outputs := []destination{{path: opts.mdOut, format: "md"}, {path: opts.jsonOut, format: "json"}}
	if err := checkDestinations(outputs, append([]string{opts.tiers}, paths...)); err != nil {
		return fail(err)
	}
	tiers, _, err := routing.LoadTiers(opts.tiers)
	if err != nil {
		return fail(fmt.Errorf("load tiers: %w", err))
	}

	report := benchmarkReport{Seed: opts.seed, MinSuccessRate: opts.minSuccess, Scenarios: []scenarioReport{}}
	var router, baseline []requestReport
	for _, path := range paths {
		file, err := routing.LoadFixtures(path)
		if err == nil {
			err = validateFixtures(file)
		}
		if err != nil {
			report.ExitCode = max(report.ExitCode, fail(fmt.Errorf("fixtures %q: %w", path, err)))
			continue
		}
		for _, scenario := range file.Scenarios {
			if opts.scenario != "" && opts.scenario != scenario.ScenarioID {
				continue
			}
			entry := runScenario(opts.seed, tiers, scenario, stderr)
			report.Scenarios = append(report.Scenarios, entry)
			report.ExitCode = max(report.ExitCode, entry.ExitCode)
			router = append(router, entry.Router.Requests...)
			baseline = append(baseline, entry.Baseline.Requests...)
		}
	}
	if len(report.Scenarios) == 0 && report.ExitCode == 0 {
		return fail(fmt.Errorf("unknown scenario %q", opts.scenario))
	}
	report.Router, report.Baseline = summarize(router), summarize(baseline)
	report.ExitCode = max(report.ExitCode, metricExit(report.Router, report.Baseline, stderr))
	if (report.Router.SuccessRate != nil && *report.Router.SuccessRate < opts.minSuccess) ||
		(report.Router.SuccessRate == nil && opts.minSuccess > 0) {
		fmt.Fprintln(stderr, "router-bench: router success rate below --min-success-rate")
		report.ExitCode = max(report.ExitCode, routing.ExitCode(routing.ErrEscalatedUnresolved))
	}
	exit := report.ExitCode
	if opts.mdOut == "" && opts.jsonOut == "" {
		if err := writeReport(stdout, opts.format, report); err != nil {
			exit = max(exit, fail(fmt.Errorf("write stdout report: %w", err)))
		}
		return exit
	}
	for _, output := range outputs {
		if output.path != "" {
			if err := output.write(report); err != nil {
				exit = max(exit, fail(err))
			}
		}
	}
	return exit
}
