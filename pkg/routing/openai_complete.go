package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

const maxOpenAIResponseBytes = 4 << 20

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIRequest struct {
	Model     string          `json:"model"`
	Messages  []openAIMessage `json:"messages"`
	MaxTokens int64           `json:"max_tokens"`
}

type openAIUsage struct {
	PromptTokens        *int64 `json:"prompt_tokens"`
	CompletionTokens    *int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
}

// Complete sends a single chat completion request for the given tier without retries.
func (p *OpenAIProvider) Complete(ctx context.Context, tier telemetry.Tier, req Request) (Response, error) {
	resp := Response{Tier: tier, UsageMissing: true}
	if p == nil {
		return resp, fmt.Errorf("%w: provider is nil", ErrInvalidInput)
	}
	model, ok := p.models[tier]
	if !ok || model == "" {
		return resp, fmt.Errorf("%w: unknown tier", ErrInvalidInput)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	start := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	extra := 0
	if req.SystemPrefix != "" {
		extra = 1
	}
	messages := make([]openAIMessage, 0, len(req.Messages)+extra)
	if req.SystemPrefix != "" {
		messages = append(messages, openAIMessage{Role: "system", Content: req.SystemPrefix})
	}
	for _, m := range req.Messages {
		messages = append(messages, openAIMessage{Role: m.Role, Content: m.Content})
	}

	payload, err := json.Marshal(openAIRequest{
		Model:     model,
		Messages:  messages,
		MaxTokens: req.MaxOutputTokens,
	})
	if err != nil {
		resp.LatencyMs = time.Since(start).Milliseconds()
		return resp, fmt.Errorf("%w: encode request failed", ErrProvider)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, p.endpoint, bytes.NewReader(payload))
	if err != nil {
		resp.LatencyMs = time.Since(start).Milliseconds()
		return resp, fmt.Errorf("%w: build request failed", ErrProvider)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key := p.apiKey.value(); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}

	client := p.client
	if client == nil {
		client = http.DefaultClient
	}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		resp.LatencyMs = time.Since(start).Milliseconds()
		return resp, mapProviderError(ctx, reqCtx, err)
	}
	defer httpResp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(httpResp.Body, maxOpenAIResponseBytes+1))
	resp.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return resp, mapProviderError(ctx, reqCtx, err)
	}
	if len(body) > maxOpenAIResponseBytes {
		return resp, fmt.Errorf("%w: response body exceeds limit", ErrProvider)
	}

	var env openAIResponse
	decodeErr := json.Unmarshal(body, &env)
	if decodeErr == nil && env.Usage != nil && env.Usage.PromptTokens != nil && env.Usage.CompletionTokens != nil {
		var cached int64
		if env.Usage.PromptTokensDetails != nil {
			cached = env.Usage.PromptTokensDetails.CachedTokens
		}
		if prompt := *env.Usage.PromptTokens; prompt >= 0 && cached > prompt {
			cached = prompt
		}
		resp.Usage = telemetry.TokenUsage{
			InputTokens:  *env.Usage.PromptTokens,
			CachedTokens: cached,
			OutputTokens: *env.Usage.CompletionTokens,
		}
		resp.UsageMissing = false
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return resp, &HTTPError{StatusCode: httpResp.StatusCode}
	}
	if decodeErr != nil || len(env.Choices) == 0 {
		return resp, fmt.Errorf("%w: invalid provider response", ErrProvider)
	}

	resp.Content = env.Choices[0].Message.Content
	return resp, nil
}

func mapProviderError(callerCtx, reqCtx context.Context, err error) error {
	if callerCtx.Err() != nil {
		return callerCtx.Err()
	}
	if errors.Is(reqCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrTimeout
	}
	return fmt.Errorf("%w: upstream request failed", ErrProvider)
}
