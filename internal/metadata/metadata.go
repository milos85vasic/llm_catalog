package metadata

import (
	"encoding/json"
	"fmt"
	"io"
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
	TMDBID int
	IMDBID string
	TVDBID int

	// Titles
	CanonicalTitle    string
	OriginalTitle     string
	AlternativeTitles []string

	// Basic
	Year          int
	ReleaseDate   string
	Runtime       int
	Rating        string
	Plot          string
	Tagline       string
	Language      string
	OriginCountry []string

	// Genres & Keywords
	Genres   []string
	Keywords []string

	// Ratings
	ScoreIMDB           float64
	ScoreRottenTomatoes int
	ScoreMetacritic     int
	ScoreTMDb           float64

	// People
	Cast   []CastMember
	Crew   []CrewMember
	Actors string // Comma-separated for backward compat

	// Artwork (URLs at original resolution)
	PosterPath        string
	BackdropPath      string
	LogoPath          string
	ClearartPath      string
	DiscartPath       string
	LocalPosterPath   string
	LocalBackdropPath string
	LocalLogoPath     string
	LocalClearartPath string
	LocalDiscartPath  string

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
	Name        string `json:"name"`
	Department  string `json:"department"`
	Job         string `json:"job"`
	ProfilePath string `json:"profile_path"`
}

// ReleaseDate represents a release date with certification.
type ReleaseDate struct {
	ISO3166_1     string `json:"iso_3166_1"`
	ReleaseDate   string `json:"release_date"`
	Certification string `json:"certification"`
	Type          int    `json:"type"`
	Note          string `json:"note"`
}

// Provider is a movie metadata source that can be searched by title/year.
// Providers that support a richer lookup (for example TMDB by numeric ID)
// expose it on the concrete type instead. OMDB is search-only: it has no
// TMDB-ID lookup endpoint, so it deliberately does not implement one.
type Provider interface {
	Search(title, year string) (*Movie, error)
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

// rateLimiter is a simple token bucket for API rate limiting.
type rateLimiter struct {
	mu       sync.Mutex
	tokens   float64
	rate     float64
	capacity float64
	last     time.Time
}

// newRateLimiter builds a strict pacer: at most one request per 1/rate seconds.
//
// The bucket used to be sized `capacity = rate` AND prefilled to `rate`, so a fresh
// limiter handed out `rate` requests (50 by default) immediately. With the parallel
// scan that produced a blast of simultaneous provider calls and 429 storms at the
// start of every run. A bucket of one keeps the first call immediate and paces the
// rest; providers are not tolerant of bursts, so there is nothing to gain by
// allowing them.
func newRateLimiter(ratePerSecond float64) *rateLimiter {
	if ratePerSecond <= 0 {
		ratePerSecond = 1
	}
	return &rateLimiter{
		rate:     ratePerSecond,
		capacity: 1,
		tokens:   1, // the first request may go immediately
		last:     time.Now(),
	}
}

func (rl *rateLimiter) wait() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(rl.last).Seconds()
	rl.tokens += elapsed * rl.rate
	if rl.tokens > rl.capacity {
		rl.tokens = rl.capacity
	}
	rl.last = now

	if rl.tokens >= 1 {
		rl.tokens--
		return
	}

	// Wait out the deficit while STILL holding the lock.
	//
	// The previous version unlocked around time.Sleep, so every concurrent caller
	// computed the same wait from the same token level and they all woke together:
	// with the parallel scan that produced a burst of simultaneous provider requests
	// and 429 storms at the start of a run. Holding the lock serialises callers, so
	// each waits its own turn instead of all charging at once.
	deficit := 1 - rl.tokens
	waitTime := deficit / rl.rate
	rl.tokens = 0
	// Advance the refill clock by the reserved interval so the next caller does not
	// refill the time we just spent sleeping.
	rl.last = rl.last.Add(time.Duration(waitTime * float64(time.Second)))
	time.Sleep(time.Duration(waitTime * float64(time.Second)))
}

// NewTMDB creates a TMDB provider client.
func NewTMDB(cfg config.TMDB) *TMDBClient {
	return &TMDBClient{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
		useBearer:   cfg.APIReadAccessToken != "",
	}
}

// NewOMDB creates an OMDB provider client with multiple API key rotation/fallback.
func NewOMDB(cfg config.OMDB) *OMDBClient {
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

// NewFanart creates a Fanart.tv provider.
func NewFanart(cfg config.FanartTV) *FanartClient {
	return &FanartClient{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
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

// OMDB has no lookup-by-TMDB-ID endpoint. Callers needing OMDB details by
// external identifier use Search with an IMDb ID (i=tt...), handled in
// SearchByIMDBID.
