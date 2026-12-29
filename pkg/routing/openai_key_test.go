package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

const dummyOpenAIKey = "dummy-test-value"

func TestOpaqueOpenAIKeyFormatting(t *testing.T) {
	cfg := OpenAIConfig{
		BaseURL: "https://example.com/v1",
		APIKey:  NewAPIKey(dummyOpenAIKey),
		Models:  driftModels(),
	}
	provider, err := NewOpenAIProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	routerCfg := Config{Tiers: testTiers(t), Policy: testPolicy(), Provider: provider}
	engine, err := NewRouter(routerCfg)
	if err != nil {
		t.Fatal(err)
	}

	checkOpenAIKeyFormatting(t, cfg)
	checkOpenAIKeyFormatting(t, &cfg)
	checkOpenAIKeyFormatting(t, *provider)
	checkOpenAIKeyFormatting(t, provider)
	checkOpenAIKeyFormatting(t, routerCfg)
	checkOpenAIKeyFormatting(t, &routerCfg)
	// Read the freshly created Engine as a value before using its mutex.
	checkOpenAIKeyFormatting(t, reflect.ValueOf(engine).Elem().Interface())
	checkOpenAIKeyFormatting(t, engine)
}

func checkOpenAIKeyFormatting[T any](t *testing.T, value T) {
	t.Helper()
	// Exercise the diagnostic for non-error %w operands without a static vet error.
	errorf := fmt.Errorf
	for _, wrapped := range []struct {
		name  string
		value any
	}{
		{"direct", value},
		{"unexported field", struct{ hidden T }{value}},
		{"slice", []T{value}},
		{"map", map[string]T{"value": value}},
	} {
		t.Run(fmt.Sprintf("%T/%s", value, wrapped.name), func(t *testing.T) {
			assertRedacted := func(method, output string) {
				t.Helper()
				keyHex := fmt.Sprintf("%x", dummyOpenAIKey)
				if strings.Contains(output, dummyOpenAIKey) || strings.Contains(strings.ToLower(output), keyHex) {
					t.Errorf("%s exposed the API key", method)
				}
			}
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%p", "%t", "%c", "%e", "%w"} {
				assertRedacted(format, fmt.Sprintf(format, wrapped.value))
			}

			assertRedacted("fmt.Errorf %w", errorf("wrapped: %w", wrapped.value).Error())

			var output bytes.Buffer
			slog.New(slog.NewTextHandler(&output, nil)).Info("test", "value", wrapped.value)
			assertRedacted("slog text", output.String())

			output.Reset()
			slog.New(slog.NewJSONHandler(&output, nil)).Info("test", "value", wrapped.value)
			assertRedacted("slog JSON", output.String())
		})
	}
}

func TestOpaqueOpenAIKeyAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name     string
		config   string
		wantAuth string
	}{
		{"decoded key", `{"APIKey":"` + dummyOpenAIKey + `"}`, "Bearer " + dummyOpenAIKey},
		{"empty key", `{"APIKey":""}`, ""},
		{"zero value", `{}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.wantAuth == "" {
					if _, present := r.Header["Authorization"]; present {
						t.Error("unexpected Authorization header")
					}
				} else if r.Header.Get("Authorization") != tc.wantAuth {
					t.Error("Authorization header did not contain the configured key")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
			}))
			defer server.Close()

			cfg := OpenAIConfig{BaseURL: server.URL, Client: server.Client(), Models: driftModels()}
			if err := json.Unmarshal([]byte(tc.config), &cfg); err != nil {
				t.Fatal(err)
			}
			provider, err := NewOpenAIProvider(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provider.Complete(context.Background(), telemetry.TierFast, testRequest("req-authorization")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOpenAIConfigJSONEmbedding(t *testing.T) {
	data := []byte(`{"APIKey":"` + dummyOpenAIKey + `","Name":"wrapper"}`)

	var value struct {
		OpenAIConfig
		Name string
	}
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if value.Name != "wrapper" || value.APIKey.value() != dummyOpenAIKey {
		t.Error("embedded config key or sibling field was not decoded")
	}

	var pointer struct {
		*OpenAIConfig
		Name string
	}
	if err := json.Unmarshal(data, &pointer); err != nil {
		t.Fatal(err)
	}
	if pointer.OpenAIConfig == nil || pointer.Name != "wrapper" || pointer.APIKey.value() != dummyOpenAIKey {
		t.Error("embedded config pointer was not initialized or fields were not decoded")
	}
}

func TestOpenAIConfigJSONKeyDecoding(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   string
		wantKey string
		wantErr string
	}{
		{"duplicate ending in null", `{"APIKey":"replacement-dummy-key","APIKey":null}`, "replacement-dummy-key", ""},
		{"null", `{"APIKey":null}`, dummyOpenAIKey, ""},
		{"missing", `{}`, dummyOpenAIKey, ""},
		{"unknown field", `{"Unknown":true}`, dummyOpenAIKey, "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := OpenAIConfig{APIKey: NewAPIKey(dummyOpenAIKey)}
			decoder := json.NewDecoder(strings.NewReader(tc.input))
			decoder.DisallowUnknownFields()
			err := decoder.Decode(&cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Decode error = %v, want an error containing %q", err, tc.wantErr)
			}
			if cfg.APIKey.value() != tc.wantKey {
				t.Error("decoded API key differs from the expected value")
			}
		})
	}
}

func TestOpenAIConfigJSONWrongKeyType(t *testing.T) {
	const baseURL = "https://example.com/v1"
	for _, input := range []string{"123", "true", "[]", "{}"} {
		t.Run(input, func(t *testing.T) {
			cfg := OpenAIConfig{APIKey: NewAPIKey(dummyOpenAIKey)}
			data := `{"APIKey":` + input + `,"BaseURL":"` + baseURL + `"}`
			decoder := json.NewDecoder(strings.NewReader(data))
			decoder.DisallowUnknownFields()

			err := decoder.Decode(&cfg)
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) || typeErr.Field != "APIKey" {
				t.Fatalf("Decode error = %v, want a type error for APIKey", err)
			}
			if cfg.BaseURL != baseURL {
				t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, baseURL)
			}
			if cfg.APIKey.value() != dummyOpenAIKey {
				t.Error("wrong-type APIKey replaced the existing key")
			}
		})
	}
}
