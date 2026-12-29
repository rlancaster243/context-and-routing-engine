package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
				APIKey:  NewAPIKey("synthetic-test-key"),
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
		APIKey:  NewAPIKey("synthetic-test-key"),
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
		APIKey:  NewAPIKey("synthetic-test-key"),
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
			APIKey:  NewAPIKey("synthetic-test-key"),
			Models:  driftModels(),
		})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("NewOpenAIProvider(%q) err = %v, want ErrInvalidInput", baseURL, err)
		}
	}
}

func TestOpenAIUsageValidation(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		prompt, cached, output int64
		wantErr                error
	}{
		{"clamp cached", 10, 12, 2, nil},
		{"negative cached", 10, -1, 2, ErrInvalidInput},
		{"negative prompt", -1, 0, 2, ErrInvalidInput},
		{"negative output", 10, 0, -1, ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d}}}`, tc.prompt, tc.output, tc.cached)
			}))
			defer server.Close()
			provider, err := NewOpenAIProvider(OpenAIConfig{BaseURL: server.URL, Models: driftModels(), Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			engine, err := NewRouter(Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: provider})
			if err != nil {
				t.Fatal(err)
			}
			resp, rec, err := engine.Execute(context.Background(), testRequest("usage"), nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Execute error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (resp.Content != "OK" || rec.InputTokens != tc.prompt || rec.CachedTokens != tc.prompt) {
				t.Fatalf("expected an answer with clamped usage, got %+v, %+v", resp, rec)
			}
		})
	}
}

func TestOpenAIKeyRedaction(t *testing.T) {
	const key = "dummy-test-value"
	cfg := OpenAIConfig{BaseURL: "https://example.com/v1", APIKey: NewAPIKey(key), Models: driftModels()}
	provider, err := NewOpenAIProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value       any
		sharpPrefix string
	}{
		{cfg, "routing.OpenAIConfig{"},
		{&cfg, "routing.OpenAIConfig{"},
		{*provider, "routing.OpenAIProvider{"},
		{provider, "routing.OpenAIProvider{"},
	} {
		value := tc.value
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			got := fmt.Sprintf(format, value)
			if strings.Contains(got, key) || !strings.Contains(got, "<REDACTED>") {
				t.Errorf("%T with %q did not redact the API key", value, format)
			}
			if format == "%#v" && !strings.HasPrefix(got, tc.sharpPrefix) {
				t.Errorf("%T with %%#v did not retain its type name", value)
			}
		}
	}
	for _, value := range []any{(*OpenAIConfig)(nil), (*OpenAIProvider)(nil)} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			if got := fmt.Sprintf(format, value); !strings.Contains(got, "nil") || strings.Contains(got, "%!") {
				t.Errorf("%T with %q = %q, want nil pointer representation", value, format, got)
			}
		}
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), key) || fields["APIKey"] != nil {
		t.Error("JSON contains the API key field or value")
	}
	if string(fields["BaseURL"]) != `"https://example.com/v1"` || fields["Models"] == nil {
		t.Error("JSON lost non-secret config fields")
	}
	var decoded OpenAIConfig
	if err := json.Unmarshal([]byte(`{"APIKey":"`+key+`","BaseURL":"https://example.com/v1"}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.APIKey.value() != key || decoded.BaseURL != cfg.BaseURL {
		t.Error("JSON did not decode the API key and base URL")
	}

	if cfg.APIKey.value() != key || provider.apiKey.value() != key {
		t.Error("formatting changed the stored API key")
	}
}

func TestOpenAIBaseURLTransport(t *testing.T) {
	for _, tc := range []struct {
		url       string
		wantValid bool
	}{
		{"http://localhost", true},
		{"http://LOCALHOST:8080", true},
		{"http://127.0.0.1", true},
		{"http://127.0.0.2:8080", true},
		{"http://[::1]", true},
		{"http://[::1]:8080", true},
		{"http://localhost.example.com", false},
		{"http://127.0.0.1.example.com", false},
		{"http://localhost.", false},
		{"http://localhoſt", false},
		{"http://example.com:8080", false},
		{"http://192.0.2.1", false},
		{"http://[2001:db8::1]", false},
		{"http://:8080", false},
		{"https:///v1", false},
		{"https://example.com/v1", true},
	} {
		t.Run(tc.url, func(t *testing.T) {
			_, err := NewOpenAIProvider(OpenAIConfig{BaseURL: tc.url, Models: driftModels()})
			if tc.wantValid && err != nil {
				t.Fatalf("valid base URL rejected: %v", err)
			}
			if !tc.wantValid && !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestOpenAIPlainHTTPLocalhostEndpoint(t *testing.T) {
	provider, err := NewOpenAIProvider(OpenAIConfig{
		BaseURL: "http://LoCaLhOsT:8080/v1/",
		Models:  driftModels(),
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "http://localhost:8080/v1/chat/completions"
	if provider.endpoint != want {
		t.Errorf("endpoint = %q, want %q", provider.endpoint, want)
	}
}
