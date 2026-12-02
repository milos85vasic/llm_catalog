package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"llm-catalog/internal/config"
)

// TMDBClient implements the TMDB API client.
type TMDBClient struct {
	cfg         config.TMDB
	client      *http.Client
	rateLimiter *rateLimiter
	useBearer   bool
}

// TMDBMovie represents a movie from TMDB API.
type TMDBMovie struct {
	ID               int     `json:"id"`
	Title            string  `json:"title"`
	OriginalTitle    string  `json:"original_title"`
	ReleaseDate      string  `json:"release_date"`
	Overview         string  `json:"overview"`
	PosterPath       string  `json:"poster_path"`
	BackdropPath     string  `json:"backdrop_path"`
	VoteAverage      float64 `json:"vote_average"`
	VoteCount        int     `json:"vote_count"`
	OriginalLanguage string  `json:"original_language"`
	GenreIDs         []int   `json:"genre_ids"`
	Adult            bool    `json:"adult"`
	Popularity       float64 `json:"popularity"`
	Video            bool    `json:"video"`
}

// TMDBSearchResponse represents the search response.
type TMDBSearchResponse struct {
	Page         int         `json:"page"`
	Results      []TMDBMovie `json:"results"`
	TotalPages   int         `json:"total_pages"`
	TotalResults int         `json:"total_results"`
}

// TMDBDetails represents full movie details.
type TMDBDetails struct {
	TMDBMovie
	IMDBID              string                     `json:"imdb_id"`
	Runtime             int                        `json:"runtime"`
	Genres              []TMDBGenre                `json:"genres"`
	ProductionCompanies []TMDBCompany              `json:"production_companies"`
	ProductionCountries []TMDBCountry              `json:"production_countries"`
	SpokenLanguages     []TMDBLanguage             `json:"spoken_languages"`
	Status              string                     `json:"status"`
	Tagline             string                     `json:"tagline"`
	Budget              int64                      `json:"budget"`
	Revenue             int64                      `json:"revenue"`
	Homepage            string                     `json:"homepage"`
	Keywords            TMDBKeywordsResponse       `json:"keywords"`
	ReleaseDates        TMDBReleaseDatesResponse   `json:"release_dates"`
	WatchProviders      TMDBWatchProvidersResponse `json:"watch/providers"`
}

type TMDBGenre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type TMDBCompany struct {
	ID            int    `json:"id"`
	LogoPath      string `json:"logo_path"`
	Name          string `json:"name"`
	OriginCountry string `json:"origin_country"`
}

type TMDBCountry struct {
	ISO3166_1 string `json:"iso_3166_1"`
	Name      string `json:"name"`
}

type TMDBLanguage struct {
	EnglishName string `json:"english_name"`
	ISO639_1    string `json:"iso_639_1"`
	Name        string `json:"name"`
}

type TMDBKeywordsResponse struct {
	ID       int           `json:"id"`
	Keywords []TMDBKeyword `json:"keywords"`
}

type TMDBKeyword struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type TMDBReleaseDatesResponse struct {
	Results []TMDBReleaseDateResult `json:"results"`
}

type TMDBReleaseDateResult struct {
	ISO3166_1    string            `json:"iso_3166_1"`
	ReleaseDates []TMDBReleaseDate `json:"release_dates"`
}

type TMDBReleaseDate struct {
	Certification string `json:"certification"`
	ISO639_1      string `json:"iso_639_1"`
	ReleaseDate   string `json:"release_date"`
	Type          int    `json:"type"`
	Note          string `json:"note"`
}

type TMDBWatchProvidersResponse struct {
	ID      int                          `json:"id"`
	Results map[string]TMDBWatchProvider `json:"results"`
}

type TMDBWatchProvider struct {
	Link     string         `json:"link"`
	Flatrate []TMDBProvider `json:"flatrate"`
	Rent     []TMDBProvider `json:"rent"`
	Buy      []TMDBProvider `json:"buy"`
	Free     []TMDBProvider `json:"free"`
}

type TMDBProvider struct {
	ProviderID      int    `json:"provider_id"`
	ProviderName    string `json:"provider_name"`
	LogoPath        string `json:"logo_path"`
	DisplayPriority int    `json:"display_priority"`
}

// TMDBCredits represents cast and crew.
type TMDBCredits struct {
	ID   int        `json:"id"`
	Cast []TMDBCast `json:"cast"`
	Crew []TMDBTrew `json:"crew"`
}

type TMDBCast struct {
	Adult              bool    `json:"adult"`
	Gender             int     `json:"gender"`
	ID                 int     `json:"id"`
	KnownForDepartment string  `json:"known_for_department"`
	Name               string  `json:"name"`
	OriginalName       string  `json:"original_name"`
	Popularity         float64 `json:"popularity"`
	ProfilePath        string  `json:"profile_path"`
	CastID             int     `json:"cast_id"`
	Character          string  `json:"character"`
	CreditID           string  `json:"credit_id"`
	Order              int     `json:"order"`
}

type TMDBTrew struct {
	Adult              bool    `json:"adult"`
	Gender             int     `json:"gender"`
	ID                 int     `json:"id"`
	KnownForDepartment string  `json:"known_for_department"`
	Name               string  `json:"name"`
	OriginalName       string  `json:"original_name"`
	Popularity         float64 `json:"popularity"`
	ProfilePath        string  `json:"profile_path"`
	CreditID           string  `json:"credit_id"`
	Department         string  `json:"department"`
	Job                string  `json:"job"`
}

type TMDBAlternativeTitlesResponse struct {
	ID     int                    `json:"id"`
	Titles []TMDBAlternativeTitle `json:"titles"`
}

type TMDBAlternativeTitle struct {
	ISO3166_1 string `json:"iso_3166_1"`
	Title     string `json:"title"`
	Type      string `json:"type"`
}

// TMDBImagesResponse represents the images response.
type TMDBImagesResponse struct {
	ID        int         `json:"id"`
	Backdrops []TMDBImage `json:"backdrops"`
	Logos     []TMDBImage `json:"logos"`
	Posters   []TMDBImage `json:"posters"`
}

type TMDBImage struct {
	AspectRatio float64 `json:"aspect_ratio"`
	Height      int     `json:"height"`
	ISO639_1    string  `json:"iso_639_1"`
	FilePath    string  `json:"file_path"`
	VoteAverage float64 `json:"vote_average"`
	VoteCount   int     `json:"vote_count"`
	Width       int     `json:"width"`
}

// NewTMDBClient creates a new TMDB client.
func NewTMDBClient(cfg config.TMDB) *TMDBClient {
	return &TMDBClient{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
		useBearer:   cfg.APIReadAccessToken != "",
	}
}

// SearchMovie searches for a movie by title and year.
func (t *TMDBClient) SearchMovie(ctx context.Context, title, year string) (*TMDBSearchResponse, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("query", title)
	if year != "" {
		params.Set("year", year)
	}
	params.Set("include_adult", "false")
	params.Set("language", "en-US")

	endpoint := t.cfg.BaseURL + "/search/movie?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	t.setAuth(req)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb search status %d: %s", resp.StatusCode, string(body))
	}

	var result TMDBSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb search: %w", err)
	}

	return &result, nil
}

// GetMovieDetails gets full movie details by TMDB ID.
func (t *TMDBClient) GetMovieDetails(ctx context.Context, tmdbID int) (*TMDBDetails, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("append_to_response", "credits,keywords,release_dates,watch/providers,images,alternative_titles")
	params.Set("language", "en-US")

	endpoint := fmt.Sprintf("%s/movie/%d?%s", t.cfg.BaseURL, tmdbID, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	t.setAuth(req)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb details request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb details status %d: %s", resp.StatusCode, string(body))
	}

	var result TMDBDetails
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb details: %w", err)
	}

	return &result, nil
}

// GetCredits gets cast and crew for a movie.
func (t *TMDBClient) GetCredits(ctx context.Context, tmdbID int) (*TMDBCredits, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("language", "en-US")

	endpoint := fmt.Sprintf("%s/movie/%d/credits?%s", t.cfg.BaseURL, tmdbID, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	t.setAuth(req)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb credits request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb credits status %d: %s", resp.StatusCode, string(body))
	}

	var result TMDBCredits
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb credits: %w", err)
	}

	return &result, nil
}

// GetAlternativeTitles gets alternative titles for a movie.
func (t *TMDBClient) GetAlternativeTitles(ctx context.Context, tmdbID int) (*TMDBAlternativeTitlesResponse, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("country", "US")

	endpoint := fmt.Sprintf("%s/movie/%d/alternative_titles?%s", t.cfg.BaseURL, tmdbID, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	t.setAuth(req)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb alt titles request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb alt titles status %d: %s", resp.StatusCode, string(body))
	}

	var result TMDBAlternativeTitlesResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb alt titles: %w", err)
	}

	return &result, nil
}

// GetImages gets movie images (posters, backdrops, logos).
func (t *TMDBClient) GetImages(ctx context.Context, tmdbID int) (*TMDBImagesResponse, error) {
	t.rateLimiter.wait()

	params := url.Values{}
	params.Set("include_image_language", "en,null")

	endpoint := fmt.Sprintf("%s/movie/%d/images?%s", t.cfg.BaseURL, tmdbID, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	t.setAuth(req)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb images request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("tmdb images status %d: %s", resp.StatusCode, string(body))
	}

	var result TMDBImagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode tmdb images: %w", err)
	}

	return &result, nil
}

// GetBestPosterURL returns the best poster URL (original size preferred).
func (t *TMDBClient) GetBestPosterURL(ctx context.Context, tmdbID int) (string, error) {
	images, err := t.GetImages(ctx, tmdbID)
	if err != nil {
		return "", err
	}

	// Prefer English posters, then null language, then any
	// Sort by vote_average * vote_count (popularity) descending
	var bestPoster *TMDBImage
	bestScore := -1.0

	for _, poster := range images.Posters {
		if poster.FilePath == "" {
			continue
		}
		score := poster.VoteAverage * float64(poster.VoteCount)
		if score > bestScore {
			bestScore = score
			bestPoster = &poster
		}
	}

	if bestPoster == nil && len(images.Posters) > 0 {
		bestPoster = &images.Posters[0]
	}

	if bestPoster != nil {
		return t.cfg.ImageBaseURL + "/original" + bestPoster.FilePath, nil
	}

	return "", nil
}

// GetBestBackdropURL returns the best backdrop URL (original size preferred).
func (t *TMDBClient) GetBestBackdropURL(ctx context.Context, tmdbID int) (string, error) {
	images, err := t.GetImages(ctx, tmdbID)
	if err != nil {
		return "", err
	}

	var bestBackdrop *TMDBImage
	bestScore := -1.0

	for _, backdrop := range images.Backdrops {
		if backdrop.FilePath == "" {
			continue
		}
		score := backdrop.VoteAverage * float64(backdrop.VoteCount)
		if score > bestScore {
			bestScore = score
			bestBackdrop = &backdrop
		}
	}

	if bestBackdrop == nil && len(images.Backdrops) > 0 {
		bestBackdrop = &images.Backdrops[0]
	}

	if bestBackdrop != nil {
		return t.cfg.ImageBaseURL + "/original" + bestBackdrop.FilePath, nil
	}

	return "", nil
}

func (t *TMDBClient) setAuth(req *http.Request) {
	if t.useBearer {
		req.Header.Set("Authorization", "Bearer "+t.cfg.APIReadAccessToken)
	} else {
		q := req.URL.Query()
		q.Set("api_key", t.cfg.APIKey)
		req.URL.RawQuery = q.Encode()
	}
}
