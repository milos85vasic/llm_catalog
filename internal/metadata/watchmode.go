package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
	case http.StatusPreconditionFailed:
		// Simkl answers 412 with {"error":"client_id_failed"} when its client id
		// is missing, wrong or suspended: a credential problem, by definition.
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

// watchmodeAPIPath is the API version segment every Watchmode request lives
// under. Operators habitually paste either "https://api.watchmode.com" or
// "https://api.watchmode.com/v1" into config; normaliseBaseURL collapses both so
// the request path is always built from one shape.
const watchmodeAPIPath = "/v1"

// WatchmodeClient implements the Watchmode API client for streaming availability.
type WatchmodeClient struct {
	apiKeys     []string
	keyIndex    int
	keyMu       sync.Mutex
	client      *http.Client
	baseURL     string
	rateLimiter *rateLimiter
}

// WatchmodeResponse represents the Watchmode title-details payload
// (GET /v1/title/{id}/details/). Field tags follow the live API: plot_overview,
// poster, backdrop, genre_names, runtime_minutes and user_rating — the earlier
// tags (overview / poster_url / rating) never existed upstream, so every field
// silently decoded to its zero value.
type WatchmodeResponse struct {
	ID            int               `json:"id"`
	Title         string            `json:"title"`
	OriginalTitle string            `json:"original_title"`
	Year          int               `json:"year"`
	IMDbID        string            `json:"imdb_id"`
	TMDbID        int               `json:"tmdb_id"`
	Type          string            `json:"type"`
	Runtime       int               `json:"runtime_minutes"`
	Rating        string            `json:"-"`
	UserRating    float64           `json:"user_rating"`
	CriticScore   float64           `json:"critic_score"`
	PosterURL     string            `json:"poster"`
	BackdropURL   string            `json:"backdrop"`
	Overview      string            `json:"plot_overview"`
	Genres        []string          `json:"genre_names"`
	Language      string            `json:"original_language"`
	ReleaseDate   string            `json:"release_date"`
	Trailer       string            `json:"trailer"`
	Sources       []WatchmodeSource `json:"sources"`
}

// WatchmodeSource is one streaming offer appended to a title-details response
// via append_to_response=sources. The details payload carries no `countries`
// list and no flat `rating`; those tags were removed rather than left to decode
// into zero values.
type WatchmodeSource struct {
	SourceName string `json:"source_name"`
	SourceID   int    `json:"source_id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Region     string `json:"region"`
	WebURL     string `json:"web_url"`
	Price      string `json:"price"`
	Format     string `json:"format"`
}

// watchmodeSearchResponse is the GET /v1/search/ payload. Watchmode ids are its
// own namespace: a TMDB id is not a Watchmode id, so a search resolves one into
// the other.
type watchmodeSearchResponse struct {
	TitleResults []struct {
		ResultType string `json:"resultType"`
		ID         int    `json:"id"`
		Name       string `json:"name"`
		Type       string `json:"type"`
		Year       int    `json:"year"`
		IMDbID     string `json:"imdb_id"`
		TMDbID     int    `json:"tmdb_id"`
		TMDbType   string `json:"tmdb_type"`
	} `json:"title_results"`
	PeopleResults []json.RawMessage `json:"people_results"`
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
		baseURL:     normalizeWatchmodeBaseURL(cfg.BaseURL),
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// normalizeWatchmodeBaseURL strips a trailing slash and any trailing /v1 segment
// so callers can configure either "https://api.watchmode.com" or
// "...com/v1" and still hit ".../v1/search/".
func normalizeWatchmodeBaseURL(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(strings.ToLower(trimmed), watchmodeAPIPath) {
		trimmed = trimmed[:len(trimmed)-len(watchmodeAPIPath)]
	}
	return strings.TrimRight(trimmed, "/")
}

func (w *WatchmodeClient) nextAPIKey() string {
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	key := w.apiKeys[w.keyIndex]
	w.keyIndex = (w.keyIndex + 1) % len(w.apiKeys)
	return key
}

// SearchByTMDBID resolves a TMDB id to Watchmode metadata. Watchmode exposes no
// TMDB-id lookup on the details endpoint (a TMDB id is not a Watchmode id), so
// this is a two-call flow: GET /v1/search/ to find the Watchmode id, then
// GET /v1/title/{id}/details/ for the record.
//
// A search that returns no title results is a healthy "no match" and yields
// (nil, nil); only a non-200 response is an error.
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
	searchParams := url.Values{}
	searchParams.Set("apiKey", apiKey)
	searchParams.Set("search_field", "tmdb_movie_id")
	searchParams.Set("search_value", fmt.Sprintf("%d", tmdbID))
	searchParams.Set("types", "movie")

	searchURL := w.baseURL + watchmodeAPIPath + "/search/?" + searchParams.Encode()

	var search watchmodeSearchResponse
	if err := w.getJSON(ctx, searchURL, &search); err != nil {
		return nil, err
	}

	if len(search.TitleResults) == 0 {
		// Documented empty result: the title simply is not in Watchmode yet.
		return nil, nil
	}

	watchmodeID := search.TitleResults[0].ID
	if watchmodeID == 0 {
		return nil, nil
	}

	detailsParams := url.Values{}
	detailsParams.Set("apiKey", apiKey)
	// Streaming offers ride along with the details call. No `regions` filter is
	// applied: a region the account is not entitled to makes the whole details
	// call fail (HTTP 400 "US is not enabled for your current plan"), which would
	// cost the title its metadata as well as its offers.
	detailsParams.Set("append_to_response", "sources")

	detailsURL := fmt.Sprintf("%s%s/title/%d/details/?%s", w.baseURL, watchmodeAPIPath, watchmodeID, detailsParams.Encode())

	var details WatchmodeResponse
	if err := w.getJSON(ctx, detailsURL, &details); err != nil {
		return nil, err
	}

	if details.TMDbID == 0 {
		details.TMDbID = tmdbID
	}
	if details.UserRating > 0 {
		details.Rating = fmt.Sprintf("%.1f", details.UserRating)
	}

	return &details, nil
}

// getJSON performs one rate-limited GET and decodes a 200 response into out.
func (w *WatchmodeClient) getJSON(ctx context.Context, endpoint string, out any) error {
	w.rateLimiter.wait()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return fmt.Errorf("create watchmode request: %w", err)
	}

	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("watchmode request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return &providerStatusError{provider: "watchmode", code: resp.StatusCode}
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode watchmode: %w", err)
	}

	return nil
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
		// Watchmode labels an offer with `name`; `source_name` is the service slug.
		name := source.Name
		if name == "" {
			name = source.SourceName
		}
		if source.SourceName == "" || name == "" {
			continue
		}
		providers[source.SourceName] = append(providers[source.SourceName], name)
	}
	m.WatchProviders = providers

	return m
}
