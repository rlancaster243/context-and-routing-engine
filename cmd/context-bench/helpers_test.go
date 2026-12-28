package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	benchFixture   = "../../testdata/ctxengine/benchmark.json"
	edgeFixture    = "../../testdata/ctxengine/edge-cases.json"
	invalidFixture = "../../testdata/ctxengine/invalid.json"
	tiersFixture   = "../../testdata/routing/tiers.json"
)

func absPath(t *testing.T, rel string) string {
	t.Helper()
	p, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// runCLI invokes run with captured output.
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// runToFiles runs the CLI writing both reports into dir and returns the code
// and the file contents.
func runToFiles(t *testing.T, dir string, args ...string) (int, []byte, []byte) {
	t.Helper()
	md := filepath.Join(dir, "r.md")
	js := filepath.Join(dir, "r.json")
	full := append([]string{"--md", md, "--json", js}, args...)
	code, _, stderr := runCLI(t, full...)
	mdb, err1 := os.ReadFile(md)
	jsb, err2 := os.ReadFile(js)
	if err1 != nil || err2 != nil {
		t.Fatalf("reports not written (code %d): %v %v\nstderr: %s", code, err1, err2, stderr)
	}
	return code, mdb, jsb
}

func decodeReport(t *testing.T, data []byte) report {
	t.Helper()
	var r report
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	return r
}

func findSession(t *testing.T, r report, id string) sessionReport {
	t.Helper()
	for _, s := range r.Sessions {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("session %q not in report", id)
	return sessionReport{}
}

// writeSessionsFixture writes a fixture document holding raw session objects.
func writeSessionsFixture(t *testing.T, sessions ...string) string {
	t.Helper()
	doc := `{"seed":42,"synthetic":true,"sessions":[` + strings.Join(sessions, ",") + `]}`
	p := filepath.Join(t.TempDir(), "fixture.json")
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// sessionJSON builds a synthetic session with n alternating tool/user turns.
func sessionJSON(id string, high, low int64, minRecent int, maxCost int64, n int) string {
	var turns []string
	for i := 0; i < n; i++ {
		role, kind := "user", "turn"
		if i%2 == 0 {
			role, kind = "tool", "tool_output"
		}
		content := fmt.Sprintf("synthetic %s payload %d %s", kind, i, strings.Repeat("word ", 60))
		turns = append(turns, fmt.Sprintf(`{"turn_index":%d,"Role":%q,"Content":%q,"kind":%q}`, i, role, content, kind))
	}
	return fmt.Sprintf(`{"session_id":%q,"SystemPrompt":"Follow the synthetic instructions.",`+
		`"constraints":[{"ID":"INV-01","Text":"Keep all synthetic records in order."}],`+
		`"active_goals":["Complete the synthetic sequence."],"open_invariants":["Preserve the synthetic prefix."],`+
		`"CompactionPolicy":{"HighWatermarkTokens":%d,"LowWatermarkTokens":%d,"MinRecentTurns":%d},`+
		`"routing":{"ID":"req-%s","Difficulty":"medium","Risk":"low","MaxCostMicroUSD":%d,"MaxOutputTokens":64},`+
		`"turns":[%s],"mutation":null}`, id, high, low, minRecent, id, maxCost, strings.Join(turns, ","))
}
