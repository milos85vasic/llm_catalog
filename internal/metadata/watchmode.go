package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"llm-catalog/internal/config"
)

// providerStatusError carries a non-success HTTP status from an upstream
// metadata provider so key-rotation loops can classify the failure from the
// status code instead of substring-matching the message text.
type providerStatusError struct {
	provider string
	code     int
}

func (e *providerStatusError) Error() string {
	return fmt.Sprintf("%s status %d", e.provider, e.code)
}

// retryable reports whether the status signals a credential or quota problem
// that a different API key could resolve. Server-side faults, decode failures
// and not-found results are not key problems, so they must not consume the
// remaining keys in the ring (which would also trip provider cooldown logic for
// an outage the caller cannot fix).
func (e *providerStatusError) retryable() bool {
	switch e.code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return false
}

// isRetryableKeyError reports whether err was caused by a credential or quota
// rejection that warrants trying the next API key.
func isRetryableKeyError(err error) bool {
	var statusErr *providerStatusError
	if errors.As(err, &statusErr) {
		return statusErr.retryable()
	}
	return false
}

// WatchmodeClient implements the Watchmode API client for streaming availability.
type WatchmodeClient struct {
	apiKeys     []string
	keyIndex    int
	keyMu       sync.Mutex
	client      *http.Client
	baseURL     string
	rateLimiter *rateLimiter
}

// WatchmodeResponse represents the Watchmode API title response.
type WatchmodeResponse struct {
	ID            int                `json:"id"`
	Title         string             `json:"title"`
	OriginalTitle string             `json:"original_title"`
	Year          int                `json:"year"`
	IMDbID        string             `json:"imdb_id"`
	TMDbID        int                `json:"tmdb_id"`
	Type          string             `json:"type"`
	Runtime       int                `json:"runtime"`
	Rating        string             `json:"rating"`
	PosterURL     string             `json:"poster_url"`
	BackdropURL   string             `json:"backdrop_url"`
	Overview      string             `json:"overview"`
	Genres        []string           `json:"genres"`
	Countries     []string           `json:"countries"`
	ReleaseDate   string             `json:"release_date"`
	ExternalIDs   map[string]string  `json:"external_ids"`
	Sources       []WatchmodeSource  `json:"sources"`
	Trailers      []WatchmodeTrailer `json:"trailers"`
}

type WatchmodeSource struct {
	SourceName  string `json:"source_name"`
	SourceID    int    `json:"source_id"`
	Type        string `json:"type"`
	Link        string `json:"link"`
	Price       string `json:"price"`
	Quality     string `json:"quality"`
	DisplayName string `json:"display_name"`
}

type WatchmodeTrailer struct {
	Source string `json:"source"`
	URL    string `json:"url"`
	Embed  string `json:"embed"`
}

// NewWatchmodeClient creates a new Watchmode client with API key rotation/fallback.
func NewWatchmodeClient(cfg config.Watchmode) *WatchmodeClient {
	apiKeys := []string{cfg.APIKey}
	if len(apiKeys) == 0 {
		apiKeys = []string{""}
	}

	return &WatchmodeClient{
		apiKeys:     apiKeys,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		baseURL:     cfg.BaseURL,
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

func (w *WatchmodeClient) nextAPIKey() string {
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	key := w.apiKeys[w.keyIndex]
	w.keyIndex = (w.keyIndex + 1) % len(w.apiKeys)
	return key
}

// SearchByTMDBID searches for a movie by TMDB ID on Watchmode.
func (w *WatchmodeClient) SearchByTMDBID(ctx context.Context, tmdbID int) (*WatchmodeResponse, error) {
	var lastErr error
	numKeys := len(w.apiKeys)

	for attempt := 0; attempt < numKeys; attempt++ {
		key := w.nextAPIKey()
		result, err := w.searchByTMDBIDWithKey(ctx, key, tmdbID)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if isRetryableKeyError(err) {
			w.rateLimiter.wait()
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("watchmode search by tmdbid failed after %d key attempts: %w", numKeys, lastErr)
}

func (w *WatchmodeClient) searchByTMDBIDWithKey(ctx context.Context, apiKey string, tmdbID int) (*WatchmodeResponse, error) {
	w.rateLimiter.wait()

	params := url.Values{}
	params.Set("apiKey", apiKey)
	params.Set("tmdb_id", fmt.Sprintf("%d", tmdbID))

	endpoint := w.baseURL + "/title/search?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create watchmode request: %w", err)
	}

	resp, err := w.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("watchmode request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, &providerStatusError{provider: "watchmode", code: resp.StatusCode}
	}

	var result WatchmodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode watchmode: %w", err)
	}

	return &result, nil
}

// ToMovie converts Watchmode response to our Movie struct.
func (w *WatchmodeResponse) ToMovie() *Movie {
	m := &Movie{
		CanonicalTitle: w.Title,
		OriginalTitle:  w.OriginalTitle,
		Plot:           w.Overview,
		Year:           w.Year,
		Runtime:        w.Runtime,
		Rating:         w.Rating,
		PosterPath:     w.PosterURL,
		BackdropPath:   w.BackdropURL,
		Genres:         w.Genres,
		OriginCountry:  w.Countries,
		ReleaseDate:    w.ReleaseDate,
	}

	if w.TMDbID > 0 {
		m.TMDBID = w.TMDbID
	}
	if w.IMDbID != "" {
		m.IMDBID = w.IMDbID
	}

	// Extract streaming providers from sources
	providers := make(map[string][]string)
	for _, source := range w.Sources {
		providers[source.SourceName] = append(providers[source.SourceName], source.DisplayName)
	}
	m.WatchProviders = providers

	return m
}
