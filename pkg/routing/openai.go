package routing

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

const (
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	defaultOpenAITimeout = 30 * time.Second
)

// APIKey holds an OpenAI-compatible API key. Its zero value represents an empty key.
type APIKey struct {
	// A closure keeps the string out of fields that fmt can traverse.
	reveal func() string
}

// NewAPIKey wraps a key for use in OpenAIConfig.
func NewAPIKey(key string) APIKey {
	if key == "" {
		return APIKey{}
	}
	return APIKey{reveal: func() string { return key }}
}

func (key APIKey) value() string {
	if key.reveal == nil {
		return ""
	}
	return key.reveal()
}

// UnmarshalText sets the key from plain text. The JSON decoder calls it for
// strings and handles type errors and null itself.
func (key *APIKey) UnmarshalText(text []byte) error {
	*key = NewAPIKey(string(text))
	return nil
}

// OpenAIConfig configures an OpenAI-compatible chat completions provider.
type OpenAIConfig struct {
	BaseURL string
	APIKey  APIKey
	Models  map[telemetry.Tier]string
	Client  *http.Client
	Timeout time.Duration
	// PromptEstimators overrides input token estimates for reservations by model tier.
	PromptEstimators map[telemetry.Tier]PromptEstimator
}

// MarshalJSON encodes the config without exposing its API key.
func (cfg OpenAIConfig) MarshalJSON() ([]byte, error) {
	type config OpenAIConfig
	return json.Marshal(struct {
		config
		APIKey *APIKey `json:",omitempty"`
	}{config: config(cfg)})
}

// OpenAIProvider calls an OpenAI-compatible chat completions endpoint.
type OpenAIProvider struct {
	endpoint         string
	apiKey           APIKey
	models           map[telemetry.Tier]string
	client           *http.Client
	timeout          time.Duration
	promptEstimators map[telemetry.Tier]PromptEstimator
}

const redactedAPIKey = "<REDACTED>"

// Format prints a copy of the config with its API key redacted.
func (cfg OpenAIConfig) Format(state fmt.State, verb rune) {
	type printableConfig struct {
		BaseURL          string
		APIKey           string
		Models           map[telemetry.Tier]string
		Client           *http.Client
		Timeout          time.Duration
		PromptEstimators map[telemetry.Tier]PromptEstimator
	}
	printable := printableConfig{
		BaseURL:          cfg.BaseURL,
		APIKey:           redactedAPIKey,
		Models:           cfg.Models,
		Client:           cfg.Client,
		Timeout:          cfg.Timeout,
		PromptEstimators: cfg.PromptEstimators,
	}
	formatOpenAI(state, verb, printable, "routing.OpenAIConfig")
}

// Format prints a copy of the provider with its API key redacted.
func (p OpenAIProvider) Format(state fmt.State, verb rune) {
	type printableProvider struct {
		endpoint         string
		apiKey           string
		models           map[telemetry.Tier]string
		client           *http.Client
		timeout          time.Duration
		promptEstimators map[telemetry.Tier]PromptEstimator
	}
	printable := printableProvider{
		endpoint:         p.endpoint,
		apiKey:           redactedAPIKey,
		models:           p.models,
		client:           p.client,
		timeout:          p.timeout,
		promptEstimators: p.promptEstimators,
	}
	formatOpenAI(state, verb, printable, "routing.OpenAIProvider")
}

func formatOpenAI(state fmt.State, verb rune, value any, typeName string) {
	if verb == 's' {
		fmt.Fprintf(state, fmt.FormatString(state, verb), fmt.Sprint(value))
		return
	}
	format := fmt.FormatString(state, verb)
	if verb == 'v' && state.Flag('#') {
		formatted := fmt.Sprintf(format, value)
		_, fields, _ := strings.Cut(formatted, "{")
		fmt.Fprint(state, typeName, "{", fields)
		return
	}
	fmt.Fprintf(state, format, value)
}

// NewOpenAIProvider validates cfg and constructs an OpenAIProvider.
func NewOpenAIProvider(cfg OpenAIConfig) (*OpenAIProvider, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil ||
		(u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" ||
		u.User != nil ||
		u.RawQuery != "" ||
		u.Fragment != "" ||
		u.ForceQuery {
		return nil, fmt.Errorf("invalid base URL: %w", ErrInvalidInput)
	}
	host := u.Hostname()
	baseURL := cfg.BaseURL
	if u.Scheme == "http" {
		switch {
		case strings.ToLower(host) == "localhost":
			// The default proxy bypass checks for exactly "localhost".
			if host != "localhost" {
				u.Host = "localhost" + u.Host[len(host):]
				baseURL = u.String()
			}
		case !net.ParseIP(host).IsLoopback():
			return nil, fmt.Errorf("plain HTTP requires a loopback host: %w", ErrInvalidInput)
		}
	}
	if len(cfg.Models) == 0 {
		return nil, fmt.Errorf("at least one model is required: %w", ErrInvalidInput)
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("timeout must be non-negative: %w", ErrInvalidInput)
	}

	models := make(map[telemetry.Tier]string, len(cfg.Models))
	for tier, model := range cfg.Models {
		if strings.TrimSpace(string(tier)) == "" || strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("tier and model name must be non-empty: %w", ErrInvalidInput)
		}
		models[tier] = model
	}

	for tier, estimator := range cfg.PromptEstimators {
		if _, ok := models[tier]; !ok || estimator == nil {
			return nil, fmt.Errorf("routing: invalid prompt estimator for tier %q: %w", tier, ErrInvalidInput)
		}
	}

	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultOpenAITimeout
	}

	var client http.Client
	if cfg.Client != nil {
		client = *cfg.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &OpenAIProvider{
		endpoint:         strings.TrimRight(baseURL, "/") + "/chat/completions",
		apiKey:           cfg.APIKey,
		models:           models,
		client:           &client,
		timeout:          timeout,
		promptEstimators: maps.Clone(cfg.PromptEstimators),
	}, nil
}

// NewOpenAIProviderFromEnv constructs an OpenAIProvider from environment variables.
func NewOpenAIProviderFromEnv() (*OpenAIProvider, error) {
	baseURL := os.Getenv("OPENAI_BASE_URL")
	if baseURL == "" {
		baseURL = defaultOpenAIBaseURL
	}

	apiKey, err := requireEnv("OPENAI_API_KEY")
	if err != nil {
		return nil, err
	}
	fastModel, err := requireEnv("OPENAI_MODEL_FAST")
	if err != nil {
		return nil, err
	}
	balancedModel, err := requireEnv("OPENAI_MODEL_BALANCED")
	if err != nil {
		return nil, err
	}
	frontierModel, err := requireEnv("OPENAI_MODEL_FRONTIER")
	if err != nil {
		return nil, err
	}

	return NewOpenAIProvider(OpenAIConfig{
		BaseURL: baseURL,
		APIKey:  NewAPIKey(apiKey),
		Models: map[telemetry.Tier]string{
			telemetry.TierFast:     fastModel,
			telemetry.TierBalanced: balancedModel,
			telemetry.TierFrontier: frontierModel,
		},
	})
}

func requireEnv(name string) (string, error) {
	v := os.Getenv(name)
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("missing %s: %w", name, ErrInvalidInput)
	}
	return v, nil
}
