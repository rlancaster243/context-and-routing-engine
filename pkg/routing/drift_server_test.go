package routing

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func driftModels() map[telemetry.Tier]string {
	return map[telemetry.Tier]string{
		telemetry.TierFast:     "model-fast",
		telemetry.TierBalanced: "model-balanced",
		telemetry.TierFrontier: "model-frontier",
	}
}

// newDriftServer serves the scripted responses of a backing mock as OpenAI-compatible JSON.
func newDriftServer(t *testing.T, backing *MockProvider, req Request) *httptest.Server {
	t.Helper()

	var attempts atomic.Int64
	models := driftModels()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer synthetic-test-key" {
			t.Errorf("unexpected request: method=%s path=%s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}

		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			MaxTokens int64 `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}

		var tier telemetry.Tier
		found := false
		for candidate, model := range models {
			if model == payload.Model {
				tier = candidate
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unknown model %q", payload.Model)
			http.Error(w, "unknown model", http.StatusBadRequest)
			return
		}

		if payload.MaxTokens != req.MaxOutputTokens {
			t.Errorf("max_tokens = %d, want %d", payload.MaxTokens, req.MaxOutputTokens)
		}

		expected := make([]Message, 0, 1+len(req.Messages))
		expected = append(expected, Message{Role: "system", Content: req.SystemPrefix})
		expected = append(expected, req.Messages...)
		if len(payload.Messages) != len(expected) {
			t.Errorf("messages len = %d, want %d", len(payload.Messages), len(expected))
		} else {
			for i, want := range expected {
				got := payload.Messages[i]
				if got.Role != want.Role || got.Content != want.Content {
					t.Errorf("message[%d] = {%q, %q}, want {%q, %q}", i, got.Role, got.Content, want.Role, want.Content)
				}
			}
		}

		attempt := attempts.Add(1)
		resp, err := backing.Complete(withAttempt(r.Context(), attempt), tier, req)
		if errors.Is(err, ErrTimeout) {
			<-r.Context().Done()
			return
		}

		body := map[string]any{
			"choices": []any{
				map[string]any{
					"message": map[string]any{
						"content": resp.Content,
					},
				},
			},
		}
		if !resp.UsageMissing {
			body["usage"] = map[string]any{
				"prompt_tokens":     resp.Usage.InputTokens,
				"completion_tokens": resp.Usage.OutputTokens,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": resp.Usage.CachedTokens,
				},
			}
		}

		status := http.StatusOK
		var he *HTTPError
		if errors.As(err, &he) {
			status = he.StatusCode
		} else if err != nil {
			t.Errorf("unexpected mock error: %v", err)
			status = http.StatusInternalServerError
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if encErr := json.NewEncoder(w).Encode(body); encErr != nil {
			t.Errorf("encode response: %v", encErr)
		}
	}))

	t.Cleanup(server.Close)
	return server
}
