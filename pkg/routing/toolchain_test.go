package routing

import (
	"os"
	"strings"
	"testing"
)

func TestDocumentedGoVersion(t *testing.T) {
	const version = "1.27.5"
	files := []struct {
		path string
		want string
	}{
		{"../../go.mod", "\ngo " + version + "\n"},
		{"../../README.md", "Go " + version + " or later"},
		{"../../docs/MODEL-TOKEN-ROUTING.md", "Go " + version + " or later"},
		{"../../docs/CONTEXT-ENGINEERING-COMPACTION.md", "Go " + version + " or later"},
	}
	for _, file := range files {
		data, err := os.ReadFile(file.path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), file.want) {
			t.Errorf("%s must declare Go %s", file.path, version)
		}
	}
}
