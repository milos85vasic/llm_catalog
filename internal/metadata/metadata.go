package metadata

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-catalog/internal/config"
)

// Movie holds enriched movie details from open-source APIs.
type Movie struct {
	// Core IDs
	TMDBID        int
	IMDBID        string
	TVDBID        int

	// Titles
	CanonicalTitle    string
	OriginalTitle     string
	AlternativeTitles []string

	// Basic
	Year           int
	ReleaseDate    string
	Runtime        int
	Plot           string
	Tagline        string
	Language       string
	OriginCountry  []string

	// Genres & Keywords
	Genres    []string
	Keywords  []string

	// Ratings
	ScoreIMDB           float64
	ScoreRottenTomatoes int
	ScoreMetacritic     int
	ScoreTMDb           float64

	// People
	Cast  []CastMember
	Crew  []CrewMember
	Actors string // Comma-separated for backward compat

	// Artwork (URLs at original resolution)
	PosterPath      string
	BackdropPath    string
	LogoPath        string
	ClearartPath    string
	DiscartPath     string
	LocalPosterPath string
	LocalBackdropPath string
	LocalLogoPath   string
	LocalClearartPath string
	LocalDiscartPath string

	// Release Info
	Certifications map[string]string
	ReleaseDates   []ReleaseDate
	WatchProviders map[string][]string

	// Status
	EnrichmentStatus  string
	EnrichmentVersion int
	LastEnrichedAt    string
	EnrichmentSources []string

	// Subtitle languages (for backward compat)
	SubtitleLanguages []string
	Quality           string
}

// CastMember represents a cast member with character.
type CastMember struct {
	Name        string `json:"name"`
	Character   string `json:"character"`
	Order       int    `json:"order"`
	ProfilePath string `json:"profile_path"`
}

// CrewMember represents a crew member.
type CrewMember struct {
	Name       string `json:"name"`
	Department string `json:"department"`
	Job        string `json:"job"`
	ProfilePath string `json:"profile_path"`
}

// ReleaseDate represents a release date with certification.
type ReleaseDate struct {
	ISO3166_1    string `json:"iso_3166_1"`
	ReleaseDate  string `json:"release_date"`
	Certification string `json:"certification"`
	Type         int    `json:"type"`
	Note         string `json:"note"`
}

// Provider is a movie metadata source.
type Provider interface {
	Search(title, year string) (*Movie, error)
	Details(tmdbID int) (*Movie, error)
	Name() string
}

// TMDB implements the Provider interface using The Movie Database API.
type TMDB struct {
	cfg         config.TMDB
	client      *http.Client
	rateLimiter *rateLimiter
	useBearer   bool
}

// OMDB implements the Provider interface using the OMDb API.
type OMDB struct {
	cfg         config.OMDB
	client      *http.Client
	rateLimiter *rateLimiter
}

// Enricher tries providers in order until one succeeds.
type Enricher struct {
	providers []Provider
	logger    *slog.Logger
}

// rateLimiter is a simple token bucket for API rate limiting.
type rateLimiter struct {
	mu       sync.Mutex
	tokens   float64
	rate     float64
	capacity float64
	last     time.Time
}

func newRateLimiter(ratePerSecond float64) *rateLimiter {
	return &rateLimiter{
		rate:     ratePerSecond,
		capacity: ratePerSecond,
		tokens:   ratePerSecond,
		last:     time.Now(),
	}
}

func (rl *rateLimiter) wait() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(rl.last).Seconds()
	rl.last = now

	rl.tokens += elapsed * rl.rate
	if rl.tokens > rl.capacity {
		rl.tokens = rl.capacity
	}

	if rl.tokens < 1 {
		waitTime := (1 - rl.tokens) / rl.rate
		rl.mu.Unlock()
		time.Sleep(time.Duration(waitTime * float64(time.Second)))
		rl.mu.Lock()
		rl.tokens = 0
	} else {
		rl.tokens--
	}
}

// NewTMDB creates a TMDB provider.
func NewTMDB(cfg config.TMDB) *TMDB {
	return &TMDB{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
		useBearer:   cfg.APIReadAccessToken != "",
	}
}

// NewOMDB creates an OMDB provider.
func NewOMDB(cfg config.OMDB) *OMDB {
	return &OMDB{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// NewEnricher creates an Enricher with providers in preference order.
func NewEnricher(tmdb *TMDB, omdb *OMDB, enableOMDB bool) *Enricher {
	providers := []Provider{tmdb}
	if enableOMDB && omdb.cfg.APIKey != "" {
		providers = append(providers, omdb)
	}
	return &Enricher{
		providers: providers,
		logger:    slog.Default(),
	}
}

// Enrich looks up a movie by title/year, trying providers in order.
func (e *Enricher) Enrich(title, year string) (*Movie, error) {
	var lastErr error
	for _, p := range e.providers {
		m, err := p.Search(title, year)
		if err != nil {
			lastErr = err
			e.logger.Warn("provider search failed", "provider", p.Name(), "error", err)
			continue
		}
		if m != nil {
			// Enrich with full details if we have a TMDB ID
			if m.TMDBID > 0 {
				if detail, err := p.Details(m.TMDBID); err == nil && detail != nil {
					return detail, nil
				}
			}
			return m, nil
		}
	}
	return nil, fmt.Errorf("all providers failed for %q (%q): %w", title, year, lastErr)
}

func (t *TMDB) Name() string { return "tmdb" }

func (t *TMDB) Search(title, year string) (*Movie, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("query", title)
	if year != "" {
		params.Set("year", year)
	}
	params.Set("include_adult", "false")

	endpoint := t.cfg.BaseURL + "/search/movie?" + params.Encode()

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if t.useBearer {
		req.Header.Set("Authorization", "Bearer "+t.cfg.APIReadAccessToken)
	} else {
		q := req.URL.Query()
		q.Set("api_key", t.cfg.APIKey)
		req.URL.RawQuery = q.Encode()
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb search status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Results []struct {
			ID               int     `json:"id"`
			Title            string  `json:"title"`
			ReleaseDate      string  `json:"release_date"`
			PosterPath       string  `json:"poster_path"`
			BackdropPath     string  `json:"backdrop_path"`
			Overview         string  `json:"overview"`
			VoteAverage      float64 `json:"vote_average"`
			OriginalLanguage string  `json:"original_language"`
		} `json:"results"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb search: %w", err)
	}

	if len(result.Results) == 0 {
		return nil, nil
	}

	r := result.Results[0]
	m := &Movie{
		TMDBID:         r.ID,
		CanonicalTitle: r.Title,
		Plot:           r.Overview,
		Language:       r.OriginalLanguage,
		ScoreIMDB:      r.VoteAverage / 2.0, // TMDB is 0-10, convert to 0-5 scale? keep raw
		PosterPath:     r.PosterPath,
		BackdropPath:   r.BackdropPath,
		ReleaseDate:    r.ReleaseDate,
	}
	if r.ReleaseDate != "" {
		if y, err := strconv.Atoi(r.ReleaseDate[:4]); err == nil {
			m.Year = y
		}
	}

	return m, nil
}

func (t *TMDB) Details(tmdbID int) (*Movie, error) {
	t.rateLimiter.wait()

	endpoint := fmt.Sprintf("%s/movie/%d", t.cfg.BaseURL, tmdbID)

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if t.useBearer {
		req.Header.Set("Authorization", "Bearer "+t.cfg.APIReadAccessToken)
	} else {
		q := req.URL.Query()
		q.Set("api_key", t.cfg.APIKey)
		req.URL.RawQuery = q.Encode()
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb details request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb details status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		ID               int     `json:"id"`
		Title            string  `json:"title"`
		ReleaseDate      string  `json:"release_date"`
		Overview         string  `json:"overview"`
		OriginalLanguage string  `json:"original_language"`
		VoteAverage      float64 `json:"vote_average"`
		Runtime          int     `json:"runtime"`
		PosterPath       string  `json:"poster_path"`
		BackdropPath     string  `json:"backdrop_path"`
		Genres           []struct {
			Name string `json:"name"`
		} `json:"genres"`
		IMDBID string `json:"imdb_id"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb details: %w", err)
	}

	m := &Movie{
		TMDBID:         result.ID,
		CanonicalTitle: result.Title,
		Plot:           result.Overview,
		Language:       result.OriginalLanguage,
		ScoreIMDB:      result.VoteAverage,
		PosterPath:     result.PosterPath,
		BackdropPath:   result.BackdropPath,
		ReleaseDate:    result.ReleaseDate,
		Runtime:        result.Runtime,
		IMDBID:         result.IMDBID,
	}
	for _, g := range result.Genres {
		m.Genres = append(m.Genres, g.Name)
	}
	if result.ReleaseDate != "" {
		if len(result.ReleaseDate) >= 4 {
			if y, err := strconv.Atoi(result.ReleaseDate[:4]); err == nil {
				m.Year = y
			}
		}
	}

	// Fetch credits for actors
	if credits, err := t.Credits(tmdbID); err == nil {
		m.Actors = credits
	}

	return m, nil
}

func (t *TMDB) Credits(tmdbID int) (string, error) {
	t.rateLimiter.wait()

	endpoint := fmt.Sprintf("%s/movie/%d/credits", t.cfg.BaseURL, tmdbID)

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	if t.useBearer {
		req.Header.Set("Authorization", "Bearer "+t.cfg.APIReadAccessToken)
	} else {
		q := req.URL.Query()
		q.Set("api_key", t.cfg.APIKey)
		req.URL.RawQuery = q.Encode()
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", nil
	}

	var result struct {
		Cast []struct {
			Name  string `json:"name"`
			Order int    `json:"order"`
		} `json:"cast"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}

	var actors []string
	for i, c := range result.Cast {
		if i >= 10 {
			break
		}
		actors = append(actors, c.Name)
	}

	return strings.Join(actors, ", "), nil
}

// PosterURL returns the full URL for a TMDB poster path.
func PosterURL(baseURL, path, size string) string {
	if path == "" {
		return ""
	}
	return baseURL + "/" + size + path
}

func (o *OMDB) Name() string { return "omdb" }

func (o *OMDB) Search(title, year string) (*Movie, error) {
	o.rateLimiter.wait()

	params := url.Values{}
	params.Set("apikey", o.cfg.APIKey)
	params.Set("t", title)
	if year != "" {
		params.Set("y", year)
	}
	params.Set("plot", "full")

	endpoint := o.cfg.BaseURL + "?" + params.Encode()

	resp, err := o.client.Get(endpoint)
	if err != nil {
		return nil, fmt.Errorf("omdb search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("omdb search status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Title      string `json:"Title"`
		Year       string `json:"Year"`
		Released   string `json:"Released"`
		Plot       string `json:"Plot"`
		Actors     string `json:"Actors"`
		Language   string `json:"Language"`
		ImdbRating string `json:"imdbRating"`
		ImdbID     string `json:"imdbID"`
		Poster     string `json:"Poster"`
		Ratings    []struct {
			Source string `json:"Source"`
			Value  string `json:"Value"`
		} `json:"Ratings"`
		Response string `json:"Response"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode omdb: %w", err)
	}

	if result.Response == "False" {
		return nil, nil
	}

	m := &Movie{
		CanonicalTitle: result.Title,
		IMDBID:         result.ImdbID,
		Plot:           result.Plot,
		Actors:         result.Actors,
		Language:       result.Language,
		PosterPath:     result.Poster,
	}
	if result.Year != "" {
		if y, err := strconv.Atoi(result.Year); err == nil {
			m.Year = y
		}
	}
	if result.ImdbRating != "" {
		if f, err := strconv.ParseFloat(result.ImdbRating, 64); err == nil {
			m.ScoreIMDB = f
		}
	}
	for _, r := range result.Ratings {
		if r.Source == "Rotten Tomatoes" {
			if v := strings.TrimSuffix(r.Value, "%"); v != "" {
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					m.ScoreRottenTomatoes = int(f)
				}
			}
		}
	}

	return m, nil
}

func (o *OMDB) Details(tmdbID int) (*Movie, error) {
	// OMDB doesn't use TMDB IDs; use Search with IMDB ID if available.
	return nil, fmt.Errorf("omdb details not implemented via tmdb id")
}
