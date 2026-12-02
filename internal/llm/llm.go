package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// LLMConfig is the parsed llm.yaml provider chain.
type LLMConfig struct {
	Providers []ProviderConfig `yaml:"providers"`
	Execution ExecutionConfig  `yaml:"execution"`
}

// ProviderConfig is a single LLM provider in the chain.
type ProviderConfig struct {
	Name         string  `yaml:"name"`
	Type         string  `yaml:"type"` // openai | anthropic | ollama
	BaseURL      string  `yaml:"base_url"`
	APIKey       string  `yaml:"api_key"`
	Model        string  `yaml:"model"`
	MaxTokens    int     `yaml:"max_tokens"`
	Temperature  float64 `yaml:"temperature"`
	QualityScore int     `yaml:"quality_score"`
	Enabled      bool    `yaml:"enabled"`
}

// ExecutionConfig controls LLM invocation behavior.
// Pointer fields distinguish "not set in YAML" (nil → apply default)
// from "explicitly set to zero" (0 → respect the zero value).
type ExecutionConfig struct {
	Sequential                bool   `yaml:"sequential"`
	MaxConcurrent             int    `yaml:"max_concurrent"`
	TimeoutSeconds            *int   `yaml:"timeout_seconds"`
	MaxRetries                *int   `yaml:"max_retries"`
	FallbackBelowQualityScore int    `yaml:"fallback_below_quality_score"`
	OnlyOnAmbiguous           bool   `yaml:"only_on_ambiguous"`
}

// LoadLLMConfig reads llm.yaml.
func LoadLLMConfig(path string) (*LLMConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read llm config %s: %w", path, err)
	}

	var cfg LLMConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse llm config %s: %w", path, err)
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (c *LLMConfig) validate() error {
	if len(c.Providers) == 0 {
		return fmt.Errorf("llm config must define at least one provider")
	}
	if c.Execution.TimeoutSeconds == nil {
		c.Execution.TimeoutSeconds = new(int)
		*c.Execution.TimeoutSeconds = 60
	}
	if c.Execution.MaxRetries == nil {
		c.Execution.MaxRetries = new(int)
		*c.Execution.MaxRetries = 2
	}
	return nil
}

// EnabledProviders returns providers sorted by quality score (highest first).
func (c *LLMConfig) EnabledProviders() []ProviderConfig {
	var enabled []ProviderConfig
	for _, p := range c.Providers {
		if p.Enabled {
			enabled = append(enabled, p)
		}
	}
	// Sort descending by quality score
	for i := 0; i < len(enabled); i++ {
		for j := i + 1; j < len(enabled); j++ {
			if enabled[j].QualityScore > enabled[i].QualityScore {
				enabled[i], enabled[j] = enabled[j], enabled[i]
			}
		}
	}
	return enabled
}

// Client makes LLM calls sequentially through the provider chain.
type Client struct {
	cfg  *LLMConfig
	mu   sync.Mutex // guards sequential execution
	http *http.Client
}

// NewClient creates an LLM client.
func NewClient(cfg *LLMConfig) *Client {
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: time.Duration(*cfg.Execution.TimeoutSeconds) * time.Second},
	}
}

// IdentifyMovie sends a prompt to identify a movie from ambiguous content.
// Tries providers in order; falls back on quality-score failure.
// Strictly sequential — one request at a time.
func (c *Client) IdentifyMovie(prompt string) (*IdentificationResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	providers := c.cfg.EnabledProviders()
	var lastErr error

	for _, p := range providers {
		result, err := c.callProvider(p, prompt)
		if err != nil {
			lastErr = err
			slog.Warn("llm provider failed", "provider", p.Name, "error", err)
			continue
		}
		if result == nil {
			continue
		}

		// Quality check: if confidence is too low and there's a fallback, try next
		if c.cfg.Execution.FallbackBelowQualityScore > 0 && result.Confidence < float64(c.cfg.Execution.FallbackBelowQualityScore)/100.0 {
			slog.Warn("llm confidence below fallback threshold", "provider", p.Name, "confidence", result.Confidence)
			lastErr = fmt.Errorf("confidence %.2f below threshold", result.Confidence)
			continue
		}

		slog.Info("llm identification succeeded", "provider", p.Name, "confidence", result.Confidence)
		return result, nil
	}

	return nil, fmt.Errorf("all llm providers failed: %w", lastErr)
}

func (c *Client) callProvider(p ProviderConfig, prompt string) (*IdentificationResult, error) {
	switch p.Type {
	case "openai":
		return c.callOpenAI(p, prompt)
	case "anthropic":
		return c.callAnthropic(p, prompt)
	case "ollama":
		return c.callOllama(p, prompt)
	default:
		return nil, fmt.Errorf("unsupported provider type %q", p.Type)
	}
}

// IdentificationResult is the LLM's movie identification output.
type IdentificationResult struct {
	Title      string  `json:"title"`
	Year       int     `json:"year"`
	Confidence float64 `json:"confidence"`
	Reasoning  string  `json:"reasoning"`
}

func (c *Client) callOpenAI(p ProviderConfig, prompt string) (*IdentificationResult, error) {
	body := map[string]interface{}{
		"model":       p.Model,
		"max_tokens":  p.MaxTokens,
		"temperature": p.Temperature,
		"messages": []map[string]string{
			{"role": "system", "content": "You are a movie identification assistant. Given a video filename or directory description, identify the most likely movie title and year. Respond with JSON only: {\"title\": \"...\", \"year\": 2024, \"confidence\": 0.95, \"reasoning\": \"...\"}"},
			{"role": "user", "content": prompt},
		},
		"response_format": map[string]string{"type": "json_object"},
	}

	return c.postJSON(p, "/chat/completions", body, func(b []byte) (*IdentificationResult, error) {
		var resp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		if len(resp.Choices) == 0 {
			return nil, nil
		}
		return parseIdentification(resp.Choices[0].Message.Content)
	})
}

func (c *Client) callAnthropic(p ProviderConfig, prompt string) (*IdentificationResult, error) {
	body := map[string]interface{}{
		"model":       p.Model,
		"max_tokens":  p.MaxTokens,
		"temperature": p.Temperature,
		"system":      "You are a movie identification assistant. Given a video filename or directory description, identify the most likely movie title and year. Respond with JSON only: {\"title\": \"...\", \"year\": 2024, \"confidence\": 0.95, \"reasoning\": \"...\"}",
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	}

	return c.postJSON(p, "/v1/messages", body, func(b []byte) (*IdentificationResult, error) {
		var resp struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		if len(resp.Content) == 0 {
			return nil, nil
		}
		return parseIdentification(resp.Content[0].Text)
	})
}

func (c *Client) callOllama(p ProviderConfig, prompt string) (*IdentificationResult, error) {
	body := map[string]interface{}{
		"model":  p.Model,
		"prompt": "You are a movie identification assistant. Respond with JSON only: {\"title\": \"...\", \"year\": 2024, \"confidence\": 0.95, \"reasoning\": \"...\"}\n\n" + prompt,
		"stream": false,
		"format": "json",
		"options": map[string]interface{}{
			"temperature": p.Temperature,
		},
	}

	return c.postJSON(p, "/api/generate", body, func(b []byte) (*IdentificationResult, error) {
		var resp struct {
			Response string `json:"response"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		return parseIdentification(resp.Response)
	})
}

func (c *Client) postJSON(p ProviderConfig, path string, body interface{}, parse func([]byte) (*IdentificationResult, error)) (*IdentificationResult, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	endpoint := strings.TrimRight(p.BaseURL, "/") + path
	req, err := http.NewRequest("POST", endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if p.Type == "anthropic" {
		req.Header.Set("x-api-key", p.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if p.Type == "openai" || p.Type == "ollama" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	maxRetries := *c.cfg.Execution.MaxRetries
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		defer resp.Body.Close()

		b, err := io.ReadAll(resp.Body)
		if err != nil {
			lastErr = err
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("status %d: %s", resp.StatusCode, string(b))
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}

		return parse(b)
	}

	return nil, fmt.Errorf("request failed after %d retries: %w", maxRetries, lastErr)
}

func parseIdentification(content string) (*IdentificationResult, error) {
	content = strings.TrimSpace(content)
	// Strip markdown code fences if present
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var result IdentificationResult
	if err := json.Unmarshal([]byte(content), &result); err != nil {
		return nil, fmt.Errorf("parse identification JSON: %w", err)
	}
	return &result, nil
}
