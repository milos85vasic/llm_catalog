// Package sdk is a typed Go client for the movie catalogue HTTP API.
//
// It exists so callers do not hand-roll HTTP, JSON and error handling against a
// service whose contract is described only in prose. It doubles as executable
// documentation: every public endpoint has a method here, and the tests exercise each
// one against a real handler.
//
// It depends only on the standard library and pkg/provider, so importing it never drags
// a web framework or this service's internals into another module.
package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIError is returned for any non-2xx response. It carries the status code so callers
// can branch on it (see IsNotFound) instead of matching strings.
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	// Message is the server's own explanation when it supplies one, else a short
	// rendering of the body.
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s %s: %s", e.Method, e.Path, http.StatusText(e.StatusCode))
	}
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.StatusCode, e.Message)
}

// IsNotFound reports whether err is a 404 from the service.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// Client talks to one catalogue instance.
type Client struct {
	baseURL    *url.URL
	httpClient *http.Client
	userAgent  string
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient supplies the HTTP client, e.g. to set a custom timeout or transport.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.httpClient = h
		}
	}
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		if strings.TrimSpace(ua) != "" {
			c.userAgent = ua
		}
	}
}

// New returns a client for baseURL, e.g. "http://127.0.0.1:8080".
//
// The URL is parsed once and stored: a malformed base URL fails here, at construction,
// rather than on the first request where the cause would be less obvious.
func New(baseURL string, opts ...Option) (*Client, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("sdk: invalid base url: %w", err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("sdk: base url %q needs a scheme and a host", baseURL)
	}
	c := &Client{
		baseURL:    parsed,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		userAgent:  "llm-catalog-sdk/1",
	}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// BaseURL returns the configured base URL, useful for building asset links.
func (c *Client) BaseURL() string { return c.baseURL.String() }

// errorEnvelope is what the API returns on failure.
type errorEnvelope struct {
	Error string `json:"error"`
}

// do performs one request and decodes a JSON response into out (when out is non-nil).
//
// A non-2xx status becomes an *APIError carrying the server's message. That matters:
// the service deliberately returns generic messages for internal faults, so the SDK must
// surface the status code rather than pretend it understood the cause.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := *c.baseURL
	u.Path = strings.TrimRight(c.baseURL.Path, "/") + path
	if query != nil {
		u.RawQuery = query.Encode()
	}

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("sdk: encode request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), payload)
	if err != nil {
		return fmt.Errorf("sdk: build request: %w", err)
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sdk: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return decodeAPIError(method, path, resp)
	}

	if out == nil {
		// Drain so the connection can be reused.
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("sdk: decode %s %s: %w", method, path, err)
	}
	return nil
}

// decodeAPIError turns a failing response into an *APIError without guessing.
func decodeAPIError(method, path string, resp *http.Response) error {
	// Bounded read: an error body is a message, not a payload.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))

	apiErr := &APIError{StatusCode: resp.StatusCode, Method: method, Path: path}
	var envelope errorEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.Error != "" {
		apiErr.Message = envelope.Error
	} else if len(bytes.TrimSpace(raw)) > 0 {
		apiErr.Message = strings.TrimSpace(string(raw))
	}
	return apiErr
}

// Health reports service liveness.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	var out Health
	if err := c.do(ctx, http.MethodGet, "/health", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
