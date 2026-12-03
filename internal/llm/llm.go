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

	"llm-catalog/internal/db"
)

// LLMConfig is the parsed llm.yaml provider chain.
type LLMConfig struct {
	Providers []ProviderConfig `yaml:"providers"`
	Execution ExecutionConfig  `yaml:"execution"`
}

// ProviderConfig is a single LLM provider in the chain.
type ProviderConfig struct {
	Name         string  `yaml:"name"`
	Type         string  `yaml:"type"` // openai | anthropic | ollama | deepseek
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
	Sequential                bool `yaml:"sequential"`
	MaxConcurrent             int  `yaml:"max_concurrent"`
	TimeoutSeconds            *int `yaml:"timeout_seconds"`
	MaxRetries                *int `yaml:"max_retries"`
	FallbackBelowQualityScore int  `yaml:"fallback_below_quality_score"`
	OnlyOnAmbiguous           bool `yaml:"only_on_ambiguous"`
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
	psm  *db.ProviderStateManager
}

// NewClient creates an LLM client.
func NewClient(cfg *LLMConfig, psm *db.ProviderStateManager) *Client {
	return &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: time.Duration(*cfg.Execution.TimeoutSeconds) * time.Second},
		psm:  psm,
	}
}

// ProviderState constants (matching db.ProviderState states).
const (
	ProviderStateHealthy     = db.ProviderStateHealthy
	ProviderStateCoolingDown = db.ProviderStateCoolingDown
	ProviderStateTesting     = db.ProviderStateTesting
	ProviderStateAuthFailed  = db.ProviderStateAuthFailed
)

// ProviderEventType constants.
const (
	EventStateTransition = db.EventStateTransition
	EventCooldownStart   = db.EventCooldownStart
	EventCooldownEnd     = db.EventCooldownEnd
	EventTestCall        = db.EventTestCall
	EventTestSuccess     = db.EventTestSuccess
	EventTestFailure     = db.EventTestFailure
	EventAdminNotified   = db.EventAdminNotified
)

// MaxCooldownSeconds is the maximum cooldown cap (5 minutes).
const MaxCooldownSeconds = 300

// MaxTestRetries is the maximum number of test call retries before extending cooldown.
const MaxTestRetries = 3

// ProviderStateConstants defines cooldown defaults per provider (in seconds).
var ProviderStateConstants = map[string]int{
	"tmdb":      1,
	"omdb":      1,
	"fanarttv":  1,
	"watchmode": 1,
	"trakt":     1,
	"simkl":     1,
	"llm":       5, // FCM Router rate limit
	"deepseek":  1, // DeepSeek rate limit
}

// ProviderEndpointTestConfig defines the test endpoint for each provider.
var ProviderEndpointTestConfig = map[string]string{
	"tmdb":      "/3/movie/550",
	"omdb":      "/?apikey=TEST&i=tt0110912",
	"fanarttv":  "/movie/550/logo",
	"watchmode": "/title/tt0110912/details",
	"trakt":     "/movies/tt0110912/summary",
	"simkl":     "/search/movie/tt0110912",
	"llm":       "/v1/chat/completions",
	"deepseek":  "/v1/chat/completions",
}

// IdentificationResult is the LLM's movie identification output.
type IdentificationResult struct {
	Title      string  `json:"title"`
	Year       int     `json:"year"`
	Confidence float64 `json:"confidence"`
	Reasoning  string  `json:"reasoning"`
}

// TokenUsage represents token usage from an LLM response.
type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ProviderError represents a structured error from an LLM provider.
type ProviderError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Type    string `json:"type"` // "rate_limit", "auth", "server", "network"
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
		// Check if provider is ready (not in cooldown or auth_failed)
		ready, err := c.isProviderReady(p.Name)
		if err != nil {
			slog.Warn("LLM provider state check failed", "provider", p.Name, "error", err)
		} else if !ready {
			slog.Warn("LLM provider not ready (cooldown or auth_failed), skipping", "provider", p.Name)
			continue
		}

		result, err := c.callProvider(p, prompt)
		if err != nil {
			lastErr = err
			// Record failure in provider state
			providerErr := extractProviderError(err)
			msg := err.Error()
			if perr := c.recordProviderFailure(p.Name, providerErr, msg); perr != nil {
				slog.Warn("failed to record provider state", "provider", p.Name, "error", perr)
			}
			slog.Warn("LLM provider failed", "provider", p.Name, "error", err)
			continue
		}
		if result == nil {
			continue
		}

		// Quality check: if confidence is too low and there's a fallback, try next
		if c.cfg.Execution.FallbackBelowQualityScore > 0 && result.Confidence < float64(c.cfg.Execution.FallbackBelowQualityScore)/100.0 {
			slog.Warn("LLM confidence below fallback threshold", "provider", p.Name, "confidence", result.Confidence)
			lastErr = fmt.Errorf("confidence %.2f below threshold", result.Confidence)
			continue
		}

		slog.Info("LLM identification succeeded", "provider", p.Name, "confidence", result.Confidence)
		return result, nil
	}

	if lastErr == nil {
		// Every provider was skipped (cooldown / auth_failed) or returned no
		// result: there is no underlying error to wrap.
		return nil, fmt.Errorf("all LLM providers failed: no provider produced a result")
	}
	return nil, fmt.Errorf("all LLM providers failed: %w", lastErr)
}

// callProvider calls a specific provider.
func (c *Client) callProvider(p ProviderConfig, prompt string) (*IdentificationResult, error) {
	switch p.Type {
	case "openai":
		return c.callOpenAI(p, prompt)
	case "anthropic":
		return c.callAnthropic(p, prompt)
	case "ollama":
		return c.callOllama(p, prompt)
	case "deepseek":
		return c.callDeepSeek(p, prompt)
	default:
		return nil, fmt.Errorf("unsupported provider type %q", p.Type)
	}
}

// callDeepSeek calls the DeepSeek API (OpenAI-compatible).
func (c *Client) callDeepSeek(p ProviderConfig, prompt string) (*IdentificationResult, error) {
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
			Usage *TokenUsage `json:"usage"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		if len(resp.Choices) == 0 {
			return nil, nil
		}

		// Track token usage from DeepSeek response
		if resp.Usage != nil {
			c.recordTokenUsage(p.Name, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens)
		}

		return parseIdentification(resp.Choices[0].Message.Content)
	})
}

// callOpenAI calls the OpenAI API.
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
			Usage *TokenUsage `json:"usage"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		if len(resp.Choices) == 0 {
			return nil, nil
		}

		// Track token usage from OpenAI response
		if resp.Usage != nil {
			c.recordTokenUsage(p.Name, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens)
		}

		return parseIdentification(resp.Choices[0].Message.Content)
	})
}

// callAnthropic calls the Anthropic API.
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
			Usage *TokenUsage `json:"usage"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, err
		}
		if len(resp.Content) == 0 {
			return nil, nil
		}

		// Track token usage from Anthropic response
		if resp.Usage != nil {
			c.recordTokenUsage(p.Name, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens)
		}

		return parseIdentification(resp.Content[0].Text)
	})
}

// callOllama calls the Ollama API.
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

// postJSON sends a POST request to a provider and parses the response.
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
	} else if p.Type == "openai" || p.Type == "ollama" || p.Type == "deepseek" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	maxRetries := *c.cfg.Execution.MaxRetries
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			if attempt < maxRetries {
				time.Sleep(time.Duration(attempt+1) * time.Second)
			}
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
			// Provider state (cooldown / auth_failed) is recorded exactly once by the
			// caller of postJSON; recording here as well double counts every 429/401/403.
			if attempt < maxRetries {
				time.Sleep(time.Duration(attempt+1) * time.Second)
			}
			continue
		}

		return parse(b)
	}

	return nil, fmt.Errorf("request failed after %d retries: %w", maxRetries, lastErr)
}

// isProviderReady checks if a provider is ready to be called (not in cooldown or auth_failed).
func (c *Client) isProviderReady(providerName string) (bool, error) {
	ps, err := c.psm.GetProviderState(providerName)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()

	// Auto-reset auth_failed after cooldown expires (24 hours)
	if ps.State == ProviderStateAuthFailed && now.After(ps.CooldownUntil) {
		ps.State = ProviderStateCoolingDown
		ps.ConsecutiveFailures = 0
		ps.RetryCount = 0
		if err := c.psm.UpdateProviderState(ps); err != nil {
			slog.Warn("failed to auto-reset auth_failed provider", "provider", providerName, "error", err)
		}
		return true, nil
	}

	if ps.State == ProviderStateAuthFailed {
		return false, nil
	}
	if ps.State == ProviderStateCoolingDown && now.Before(ps.CooldownUntil) {
		return false, nil
	}
	return true, nil
}

// recordProviderFailure records a provider failure in the provider state.
func (c *Client) recordProviderFailure(providerName string, errorCode *int, errorMessage string) error {
	ps, err := c.psm.GetProviderState(providerName)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	if errorCode != nil {
		ps.LastErrorCode = errorCode
	}
	ps.LastErrorMessage = errorMessage
	ps.LastFailureAt = &now
	ps.ConsecutiveFailures++
	ps.UpdatedAt = now
	ps.TotalFailures++

	// Determine new state and cooldown
	if errorCode != nil && (*errorCode == 401 || *errorCode == 403) {
		ps.State = ProviderStateAuthFailed
		ps.CooldownUntil = now.Add(24 * time.Hour)
		ps.TotalAuthFailures++
		if err := c.psm.UpdateProviderState(ps); err != nil {
			return err
		}
		// Record admin notification event
		if err := c.psm.RecordProviderEvent(providerName, EventStateTransition,
			nil, &ps.State, errorCode, errorMessage, nil, nil); err != nil {
			slog.Warn("record admin notification event failed", "provider", providerName, "error", err)
		}
		// Notify admin
		if err := c.notifyAdminIfNeeded(providerName, ps); err != nil {
			slog.Warn("admin notification failed", "provider", providerName, "error", err)
		}
		return nil
	}

	// Calculate cooldown with exponential backoff
	baseCooldown := ProviderStateConstants[providerName]
	if baseCooldown == 0 {
		baseCooldown = 1
	}
	cooldownSeconds := baseCooldown
	if ps.ConsecutiveFailures > 1 {
		cooldownSeconds = baseCooldown * (1 << (ps.ConsecutiveFailures - 1))
		if cooldownSeconds > MaxCooldownSeconds {
			cooldownSeconds = MaxCooldownSeconds
		}
	}
	ps.CooldownUntil = now.Add(time.Duration(cooldownSeconds) * time.Second)
	ps.State = ProviderStateCoolingDown

	if err := c.psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return c.psm.RecordProviderEvent(providerName, EventCooldownStart,
		nil, &ps.State, errorCode, errorMessage, &cooldownSeconds, nil)
}

// recordProviderSuccess records a successful API call for a provider.
func (c *Client) recordProviderSuccess(providerName string) error {
	ps, err := c.psm.GetProviderState(providerName)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ps.State = ProviderStateHealthy
	ps.ConsecutiveFailures = 0
	ps.RetryCount = 0
	ps.LastSuccessAt = &now
	ps.LastErrorCode = nil
	ps.LastErrorMessage = ""
	ps.CooldownUntil = now
	ps.UpdatedAt = now

	if err := c.psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return c.psm.RecordProviderEvent(providerName, EventStateTransition,
		nil, &ps.State, nil, "", nil, nil)
}

// recordTokenUsage records token usage from a provider response.
func (c *Client) recordTokenUsage(providerName string, promptTokens, completionTokens, totalTokens int) {
	ps, err := c.psm.GetProviderState(providerName)
	if err != nil {
		slog.Warn("failed to get provider state for token tracking", "provider", providerName, "error", err)
		return
	}
	ps.TotalTokens += totalTokens
	ps.TotalPromptTokens += promptTokens
	ps.TotalCompletionTokens += completionTokens
	ps.TotalRequests++
	ps.UpdatedAt = time.Now().UTC()
	if err := c.psm.UpdateProviderState(ps); err != nil {
		slog.Warn("failed to record token usage", "provider", providerName, "error", err)
	}
}

// extractProviderError extracts an HTTP status code from an error message.
// Provider errors may contain status codes in various formats.
func extractProviderError(err error) *int {
	if err == nil {
		return nil
	}
	errStr := err.Error()
	// Try to extract a 3-digit HTTP status code from the error message
	for i := 0; i <= len(errStr)-3; i++ {
		if errStr[i] >= '0' && errStr[i] <= '9' &&
			errStr[i+1] >= '0' && errStr[i+1] <= '9' &&
			errStr[i+2] >= '0' && errStr[i+2] <= '9' {
			code := 0
			fmt.Sscanf(errStr[i:i+3], "%d", &code)
			if code >= 100 && code <= 599 {
				return &code
			}
		}
	}
	return nil
}

// parseIdentification parses an LLM identification response.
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

// notifyAdminIfNeeded sends an admin notification if the provider has failed 3+ times consecutively.
func (c *Client) notifyAdminIfNeeded(providerName string, ps *db.ProviderState) error {
	if ps.ConsecutiveFailures < 3 {
		return nil
	}
	now := time.Now().UTC()
	if ps.AdminNotifiedAt != nil && now.Sub(*ps.AdminNotifiedAt) < time.Hour {
		return nil // Already notified recently
	}
	ps.AdminNotifiedAt = &now
	if err := c.psm.UpdateProviderState(ps); err != nil {
		return err
	}
	return c.psm.RecordProviderEvent(providerName, EventAdminNotified,
		nil, &ps.State, ps.LastErrorCode, ps.LastErrorMessage, nil, nil)
}
