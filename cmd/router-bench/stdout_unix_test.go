//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestClosedStdoutPipe(t *testing.T) {
	if os.Getenv("ROUTER_BENCH_TEST_CLOSED_STDOUT") == "1" {
		os.Args = []string{"router-bench", "--tiers", fixture("tiers.json"), "--fixtures", fixture("benchmark.json")}
		main()
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestClosedStdoutPipe$")
	cmd.Env = append(os.Environ(), "ROUTER_BENCH_TEST_CLOSED_STDOUT=1")
	cmd.Stdout = writer
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	err = cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("closed stdout pipe: want exit 2, got %v (%s)", err, diagnostic.String())
	}
	if !strings.Contains(diagnostic.String(), "write stdout report") {
		t.Fatalf("missing stdout write diagnostic: %s", diagnostic.String())
	}
}
