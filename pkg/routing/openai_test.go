package routing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestOpenAIAdapterErrors(t *testing.T) {
	tests := []struct {
		name             string
		status           int
		body             string
		wantErr          error
		wantHTTPStatus   int
		wantUsageMissing bool
	}{
		{
			name:    "malformed-json",
			status:  http.StatusOK,
			body:    `{"choices": [`,
			wantErr: ErrProvider,
		},
		{
			name:    "empty-choices",
			status:  http.StatusOK,
			body:    `{"choices":[]}`,
			wantErr: ErrProvider,
		},
		{
			name:             "missing-usage",
			status:           http.StatusOK,
			body:             `{"choices":[{"message":{"role":"assistant","content":"synthetic ok"}}]}`,
			wantUsageMissing: true,
		},
		{
			name:           "http-400",
			status:         http.StatusBadRequest,
			body:           `{"error":{"message":"bad request"}}`,
			wantHTTPStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			p, err := NewOpenAIProvider(OpenAIConfig{
				BaseURL: srv.URL,
				APIKey:  "synthetic-test-key",
				Models:  driftModels(),
			})
			if err != nil {
				t.Fatalf("NewOpenAIProvider: %v", err)
			}

			resp, err := p.Complete(context.Background(), telemetry.TierFast, testRequest("req-openai-"+tc.name))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Complete err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantHTTPStatus != 0 {
				var httpErr *HTTPError
				if !errors.As(err, &httpErr) || httpErr.StatusCode != tc.wantHTTPStatus {
					t.Fatalf("Complete err = %v, want *HTTPError(%d)", err, tc.wantHTTPStatus)
				}
				return
			}
			if err != nil {
				t.Fatalf("Complete unexpected err: %v", err)
			}
			if resp.UsageMissing != tc.wantUsageMissing {
				t.Fatalf("UsageMissing = %v, want %v", resp.UsageMissing, tc.wantUsageMissing)
			}
		})
	}
}

func TestOpenAINoRedirect(t *testing.T) {
	var redirected atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			redirected.Store(true)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"should not follow"}}]}`))
			return
		}
		http.Redirect(w, r, "/redirected", http.StatusFound)
	}))
	defer srv.Close()

	p, err := NewOpenAIProvider(OpenAIConfig{
		BaseURL: srv.URL,
		APIKey:  "synthetic-test-key",
		Models:  driftModels(),
	})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}

	_, err = p.Complete(context.Background(), telemetry.TierFast, testRequest("req-redirect"))
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusFound {
		t.Fatalf("Complete err = %v, want *HTTPError(302)", err)
	}
	if redirected.Load() {
		t.Fatalf("redirect target was called")
	}
}

func TestOpenAICanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p, err := NewOpenAIProvider(OpenAIConfig{
		BaseURL: srv.URL,
		APIKey:  "synthetic-test-key",
		Models:  driftModels(),
	})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := p.Complete(ctx, telemetry.TierFast, testRequest("req-canceled")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Complete err = %v, want context.Canceled", err)
	}
}

func TestOpenAIFromEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer srv.Close()

	models := driftModels()
	t.Setenv("OPENAI_BASE_URL", srv.URL)
	t.Setenv("OPENAI_API_KEY", "synthetic-test-key")
	t.Setenv("OPENAI_MODEL_FAST", models[telemetry.TierFast])
	t.Setenv("OPENAI_MODEL_BALANCED", models[telemetry.TierBalanced])
	t.Setenv("OPENAI_MODEL_FRONTIER", models[telemetry.TierFrontier])

	p, err := NewOpenAIProviderFromEnv()
	if err != nil {
		t.Fatalf("NewOpenAIProviderFromEnv: %v", err)
	}
	if _, err := p.Complete(context.Background(), telemetry.TierFast, testRequest("req-env")); err != nil {
		t.Fatalf("Complete from env: %v", err)
	}

	t.Setenv("OPENAI_API_KEY", "")
	if _, err := NewOpenAIProviderFromEnv(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("NewOpenAIProviderFromEnv empty key err = %v, want ErrInvalidInput", err)
	}
}

func TestOpenAIInvalidConfig(t *testing.T) {
	for _, baseURL := range []string{"ftp://example.com", "https://user:pass@example.com"} {
		_, err := NewOpenAIProvider(OpenAIConfig{
			BaseURL: baseURL,
			APIKey:  "synthetic-test-key",
			Models:  driftModels(),
		})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("NewOpenAIProvider(%q) err = %v, want ErrInvalidInput", baseURL, err)
		}
	}
}
