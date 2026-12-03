package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-catalog/internal/config"
)

// OMDBClient implements the OMDb API client with multiple API key rotation/fallback.
type OMDBClient struct {
	apiKeys     []string
	keyIndex    int
	keyMu       sync.Mutex // guards keyIndex rotation
	client      *http.Client
	baseURL     string
	rateLimiter *rateLimiter
}

// OMDBResponse represents the OMDB API response.
type OMDBResponse struct {
	Title      string       `json:"Title"`
	Year       string       `json:"Year"`
	Rated      string       `json:"Rated"`
	Released   string       `json:"Released"`
	Runtime    string       `json:"Runtime"`
	Genre      string       `json:"Genre"`
	Director   string       `json:"Director"`
	Writer     string       `json:"Writer"`
	Actors     string       `json:"Actors"`
	Plot       string       `json:"Plot"`
	Language   string       `json:"Language"`
	Country    string       `json:"Country"`
	Awards     string       `json:"Awards"`
	Poster     string       `json:"Poster"`
	Ratings    []OMDBRating `json:"Ratings"`
	Metascore  string       `json:"Metascore"`
	ImdbRating string       `json:"imdbRating"`
	ImdbVotes  string       `json:"imdbVotes"`
	ImdbID     string       `json:"imdbID"`
	Type       string       `json:"Type"`
	DVD        string       `json:"DVD"`
	BoxOffice  string       `json:"BoxOffice"`
	Production string       `json:"Production"`
	Website    string       `json:"Website"`
	Response   string       `json:"Response"`
	Error      string       `json:"Error"`
}

type OMDBRating struct {
	Source string `json:"Source"`
	Value  string `json:"Value"`
}

// NewOMDBClient creates a new OMDB client with multiple API keys.
func NewOMDBClient(cfg config.OMDB) *OMDBClient {
	apiKeys := cfg.APIKeys
	if len(apiKeys) == 0 && cfg.APIKey != "" {
		apiKeys = []string{cfg.APIKey}
	}
	if len(apiKeys) == 0 {
		apiKeys = []string{""}
	}

	return &OMDBClient{
		apiKeys:     apiKeys,
		baseURL:     cfg.BaseURL,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// nextAPIKey returns the next API key in rotation, advancing the index.
func (o *OMDBClient) nextAPIKey() string {
	o.keyMu.Lock()
	defer o.keyMu.Unlock()
	key := o.apiKeys[o.keyIndex]
	o.keyIndex = (o.keyIndex + 1) % len(o.apiKeys)
	return key
}

// SearchByTitle searches for a movie by title and year, rotating API keys on failure.
func (o *OMDBClient) SearchByTitle(ctx context.Context, title, year string) (*OMDBResponse, error) {
	var lastErr error
	numKeys := len(o.apiKeys)

	for attempt := 0; attempt < numKeys; attempt++ {
		key := o.nextAPIKey()
		result, err := o.searchByTitleWithKey(ctx, key, title, year)
		if err == nil {
			return result, nil
		}
		lastErr = err

		// Check if it's an auth/rate-limit error, rotate key
		if strings.Contains(err.Error(), "rate limit") || strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "403") {
			o.rateLimiter.wait()
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("omdb search failed after %d key attempts: %w", numKeys, lastErr)
}

func (o *OMDBClient) searchByTitleWithKey(ctx context.Context, apiKey, title, year string) (*OMDBResponse, error) {
	o.rateLimiter.wait()

	params := url.Values{}
	params.Set("apikey", apiKey)
	params.Set("t", title)
	if year != "" {
		params.Set("y", year)
	}
	params.Set("plot", "full")
	params.Set("r", "json")

	endpoint := o.clientBaseURL() + "?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("omdb search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("omdb search status %d", resp.StatusCode)
	}

	var result OMDBResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode omdb: %w", err)
	}

	if result.Response == "False" {
		return nil, omdbStatusError(result.Error)
	}

	return &result, nil
}

// SearchByIMDBID searches for a movie by IMDB ID, rotating API keys on failure.
func (o *OMDBClient) SearchByIMDBID(ctx context.Context, imdbID string) (*OMDBResponse, error) {
	var lastErr error
	numKeys := len(o.apiKeys)

	for attempt := 0; attempt < numKeys; attempt++ {
		key := o.nextAPIKey()
		result, err := o.searchByIMDBIDWithKey(ctx, key, imdbID)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if strings.Contains(err.Error(), "rate limit") || strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "403") {
			o.rateLimiter.wait()
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("omdb search by imdbid failed after %d key attempts: %w", numKeys, lastErr)
}

func (o *OMDBClient) searchByIMDBIDWithKey(ctx context.Context, apiKey, imdbID string) (*OMDBResponse, error) {
	o.rateLimiter.wait()

	params := url.Values{}
	params.Set("apikey", apiKey)
	params.Set("i", imdbID)
	params.Set("plot", "full")
	params.Set("r", "json")

	endpoint := o.clientBaseURL() + "?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("omdb search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("omdb search status %d", resp.StatusCode)
	}

	var result OMDBResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode omdb: %w", err)
	}

	if result.Response == "False" {
		return nil, omdbStatusError(result.Error)
	}

	return &result, nil
}

func (o *OMDBClient) clientBaseURL() string {
	if o.baseURL == "" {
		return "http://www.omdbapi.com"
	}
	return o.baseURL
}

// ToMovie converts OMDB response to our Movie struct.
func (o *OMDBResponse) ToMovie() *Movie {
	m := &Movie{
		CanonicalTitle: o.Title,
		IMDBID:         o.ImdbID,
		Plot:           o.Plot,
		Actors:         o.Actors,
		Language:       o.Language,
		PosterPath:     o.Poster,
	}

	if o.Year != "" {
		if y, err := strconv.Atoi(o.Year); err == nil {
			m.Year = y
		}
	}

	if o.ImdbRating != "" {
		if f, err := strconv.ParseFloat(o.ImdbRating, 64); err == nil {
			m.ScoreIMDB = f
		}
	}

	if o.Metascore != "" {
		if mscore, err := strconv.Atoi(o.Metascore); err == nil {
			m.ScoreMetacritic = mscore
		}
	}

	for _, r := range o.Ratings {
		if r.Source == "Rotten Tomatoes" {
			if v := strings.TrimSuffix(r.Value, "%"); v != "" {
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					m.ScoreRottenTomatoes = int(f)
				}
			}
		}
	}

	if o.Genre != "" {
		m.Genres = strings.Split(o.Genre, ", ")
	}

	if o.Runtime != "" {
		// Runtime format: "120 min"
		if strings.HasSuffix(o.Runtime, " min") {
			if rt, err := strconv.Atoi(strings.TrimSuffix(o.Runtime, " min")); err == nil {
				m.Runtime = rt
			}
		}
	}

	if o.Rated != "" {
		m.Certifications = map[string]string{"US": o.Rated}
	}

	if o.Awards != "" {
		// Store awards in a field if we add it
	}

	if o.BoxOffice != "" && o.BoxOffice != "N/A" {
		// Store box office
	}

	if o.Production != "" && o.Production != "N/A" {
		// Store production company
	}

	if o.Website != "" && o.Website != "N/A" {
		// Store website
	}

	return m
}

// omdbStatusError classifies OMDB's Response="False" payloads.
//
// Only a genuine miss is reported as errNotFound. Anything else - notably
// "Invalid API key!" - stays a real provider failure so key rotation and the
// health cooldown still do their job instead of being masked as "no match".
func omdbStatusError(message string) error {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "not found"):
		return fmt.Errorf("%w: omdb: %s", errNotFound, message)
	case strings.Contains(lower, "incorrect imdb id"):
		return fmt.Errorf("%w: omdb: %s", errNotFound, message)
	default:
		return fmt.Errorf("omdb: %s", message)
	}
}
