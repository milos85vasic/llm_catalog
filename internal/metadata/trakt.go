package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"llm-catalog/internal/config"
)

// TraktClient implements the Trakt.tv API client for movie metadata and streaming.
type TraktClient struct {
	apiKeys     []string
	keyIndex    int
	keyMu       sync.Mutex
	client      *http.Client
	baseURL     string
	rateLimiter *rateLimiter
}

// TraktMovie represents a movie from Trakt API.
type TraktMovie struct {
	Title           string   `json:"title"`
	Year            int      `json:"year"`
	IDs             TraktIDs `json:"ids"`
	Overview        string   `json:"overview"`
	Tagline         string   `json:"tagline"`
	Runtime         int      `json:"runtime"`
	Released        string   `json:"released"`
	Language        string   `json:"language"`
	Genres          []string `json:"genres"`
	Trailer         string   `json:"trailer"`
	Homepage        string   `json:"homepage"`
	Rating          float64  `json:"rating"`
	Votes           int      `json:"votes"`
	CommunityRating struct {
		Rating  float64 `json:"rating"`
		Votes   int     `json:"votes"`
		BasedOn int     `json:"based_on"`
	} `json:"community_rating"`
}

type TraktIDs struct {
	Trakt int    `json:"trakt"`
	Slug  string `json:"slug"`
	IMDB  string `json:"imdb"`
	TMDB  int    `json:"tmdb"`
	TVDB  int    `json:"tvdb"`
}

// TraktRating represents ratings from Trakt.
type TraktRating struct {
	Rating  float64 `json:"rating"`
	Votes   int     `json:"votes"`
	BasedOn int     `json:"based_on"`
}

// traktSearchResult is one entry of GET /search/{id_type}/{id}. Trakt wraps the
// media object in a typed envelope; with extended=full the nested movie carries
// the same fields as a /movies/{id} lookup.
type traktSearchResult struct {
	Type  string     `json:"type"`
	Score int        `json:"score"`
	Movie TraktMovie `json:"movie"`
}

// NewTraktClient creates a new Trakt client with API key rotation/fallback.
func NewTraktClient(cfg config.Trakt) *TraktClient {
	apiKeys := []string{cfg.ClientID}
	if len(apiKeys) == 0 {
		apiKeys = []string{""}
	}

	return &TraktClient{
		apiKeys:     apiKeys,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		baseURL:     strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// trimmedBaseURL is the configured base URL without a trailing slash, so paths
// can be appended without producing a double slash.
func (t *TraktClient) trimmedBaseURL() string {
	return strings.TrimRight(t.baseURL, "/")
}

// addHeaders applies the two headers every Trakt API request requires:
// trakt-api-key (the client id) and trakt-api-version: 2. The client secret is a
// write-path credential and is never sent on reads.
func (t *TraktClient) addHeaders(req *http.Request, apiKey string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("trakt-api-key", apiKey)
	req.Header.Set("trakt-api-version", "2")
}

func (t *TraktClient) nextAPIKey() string {
	t.keyMu.Lock()
	defer t.keyMu.Unlock()
	key := t.apiKeys[t.keyIndex]
	t.keyIndex = (t.keyIndex + 1) % len(t.apiKeys)
	return key
}

// GetMovie resolves movie details from a TMDB id.
//
// The enricher holds TMDB ids, and TMDB ids are NOT Trakt ids: /movies/{id} is
// the Trakt id namespace, so handing it a TMDB id returns HTTP 404 for most
// titles and — worse — a completely different movie for the minority whose
// numbers happen to collide. GET /search/tmdb/{id}?type=movie is the documented
// id-lookup endpoint; with extended=full it returns the complete movie record,
// so one call replaces the wrong one.
func (t *TraktClient) GetMovie(ctx context.Context, tmdbID int) (*TraktMovie, error) {
	var lastErr error
	numKeys := len(t.apiKeys)

	for attempt := 0; attempt < numKeys; attempt++ {
		key := t.nextAPIKey()
		result, err := t.getMovieWithKey(ctx, key, tmdbID)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if isRetryableKeyError(err) {
			t.rateLimiter.wait()
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("trakt get movie failed after %d key attempts: %w", numKeys, lastErr)
}

func (t *TraktClient) getMovieWithKey(ctx context.Context, apiKey string, tmdbID int) (*TraktMovie, error) {
	t.rateLimiter.wait()

	endpoint := fmt.Sprintf("%s/search/tmdb/%d?type=movie&extended=full", t.trimmedBaseURL(), tmdbID)

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create trakt request: %w", err)
	}

	t.addHeaders(req, apiKey)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("trakt request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &providerStatusError{provider: "trakt", code: resp.StatusCode}
	}

	var results []traktSearchResult
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, fmt.Errorf("decode trakt: %w", err)
	}

	// Trakt answers an unknown id with 200 and an empty array: a healthy
	// "no match", not a provider failure and not a key problem.
	if len(results) == 0 {
		return nil, nil
	}

	result := results[0].Movie
	return &result, nil
}

// GetMovieBySlug gets movie details by Trakt slug.
func (t *TraktClient) GetMovieBySlug(ctx context.Context, slug string) (*TraktMovie, error) {
	var lastErr error
	numKeys := len(t.apiKeys)

	for attempt := 0; attempt < numKeys; attempt++ {
		key := t.nextAPIKey()
		result, err := t.getMovieBySlugWithKey(ctx, key, slug)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if isRetryableKeyError(err) {
			t.rateLimiter.wait()
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("trakt get movie by slug failed after %d key attempts: %w", numKeys, lastErr)
}

func (t *TraktClient) getMovieBySlugWithKey(ctx context.Context, apiKey, slug string) (*TraktMovie, error) {
	t.rateLimiter.wait()

	endpoint := fmt.Sprintf("%s/movies/%s?extended=full", t.trimmedBaseURL(), url.PathEscape(slug))

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create trakt request: %w", err)
	}

	t.addHeaders(req, apiKey)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("trakt request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &providerStatusError{provider: "trakt", code: resp.StatusCode}
	}

	var result TraktMovie
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode trakt: %w", err)
	}

	return &result, nil
}

// ToMovie converts Trakt response to our Movie struct.
func (m *TraktMovie) ToMovie() *Movie {
	movie := &Movie{
		CanonicalTitle: m.Title,
		OriginalTitle:  m.Title,
		Plot:           m.Overview,
		Tagline:        m.Tagline,
		Year:           m.Year,
		Runtime:        m.Runtime,
		Language:       m.Language,
		Genres:         m.Genres,
		ReleaseDate:    m.Released,
	}

	// Only set Rating when a rating exists: formatting an absent rating as "0.0"
	// would let the enricher overwrite a real score from another provider.
	if m.Rating > 0 {
		movie.Rating = fmt.Sprintf("%.1f", m.Rating)
		movie.ScoreIMDB = m.Rating
	}

	if m.IDs.TMDB > 0 {
		movie.TMDBID = m.IDs.TMDB
	}
	if m.IDs.IMDB != "" {
		movie.IMDBID = m.IDs.IMDB
	}
	if m.Rating > 0 {
		movie.ScoreIMDB = m.Rating
	}

	return movie
}
