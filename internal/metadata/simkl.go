package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"llm-catalog/internal/config"
)

// Simkl identifies the calling application on every request. The Simkl API
// requires three URL parameters — client_id, app-name, app-version — plus a
// descriptive User-Agent header; omitting any of them fails the request with
// HTTP 412 Precondition Failed before the path or credentials are even looked at.
//
// config.Simkl has no app_name / app_version fields today, so the identity is
// pinned here. When those config fields are added, read them in NewSimklClient
// and fall back to these defaults.
const (
	simklAppName    = "llm-catalog"
	simklAppVersion = "1.0"
	simklUserAgent  = simklAppName + "/" + simklAppVersion
)

// SimklClient implements the Simkl API client for movie metadata.
type SimklClient struct {
	clientID     string
	clientSecret string
	client       *http.Client
	// redirectClient stops at the first redirect: GET /redirect answers with a
	// 301 whose Location header carries the Simkl id. Following it would fetch a
	// public HTML page and lose the id entirely.
	redirectClient *http.Client
	baseURL        string
	rateLimiter    *rateLimiter
}

// SimklMovie represents a movie from the Simkl /movies/{id} endpoint.
type SimklMovie struct {
	Title    string `json:"title"`
	Year     int    `json:"year"`
	Type     string `json:"type"`
	Overview string `json:"overview"`
	Tagline  string `json:"tagline"`
	Runtime  int    `json:"runtime"`
	Released string `json:"released"`
	Language string `json:"language"`
	// OriginalLanguage is the field Simkl populates; Language is kept for
	// payloads that carry it directly.
	OriginalLanguage string         `json:"original_language"`
	Country          string         `json:"country"`
	Certification    string         `json:"certification"`
	Director         string         `json:"director"`
	Genres           []string       `json:"genres"`
	Rating           float64        `json:"rating"`
	Votes            int            `json:"votes"`
	Ratings          SimklRatings   `json:"ratings"`
	Trailers         []SimklTrailer `json:"trailers"`
	IDs              SimklIDs       `json:"ids"`
}

// SimklRatings holds the per-provider rating blocks Simkl returns in place of a
// single flat rating field.
type SimklRatings struct {
	Simkl SimklRating `json:"simkl"`
	IMDB  SimklRating `json:"imdb"`
	TMDB  SimklRating `json:"tmdb"`
}

// SimklRating is one provider's rating block.
type SimklRating struct {
	Rating float64 `json:"rating"`
	Votes  int     `json:"votes"`
}

// SimklTrailer is one trailer reference. Simkl stores the YouTube video id, not
// a URL, and only returns trailers with extended=full.
type SimklTrailer struct {
	Name    string `json:"name"`
	YouTube string `json:"youtube"`
	Size    int    `json:"size"`
	Type    string `json:"type"`
}

// SimklIDs holds the cross-provider ids Simkl echoes back. Simkl sends tmdb and
// tvdb as JSON *strings* ("27205", "113") while simkl and trakt are numbers, so
// the type decodes both forms instead of failing the whole payload.
type SimklIDs struct {
	Simkl int    `json:"simkl"`
	IMDB  string `json:"imdb"`
	TMDB  int    `json:"tmdb"`
	TVDB  int    `json:"tvdb"`
	Trakt int    `json:"trakt"`
	Slug  string `json:"slug"`
}

// flexInt decodes a JSON number, a JSON numeric string, or null.
type flexInt int

func (f *flexInt) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = 0
		return nil
	}
	trimmed = strings.Trim(trimmed, `"`)
	if trimmed == "" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return fmt.Errorf("flexInt: %w", err)
	}
	*f = flexInt(n)
	return nil
}

// UnmarshalJSON accepts the mixed number/string id shapes Simkl emits.
func (s *SimklIDs) UnmarshalJSON(data []byte) error {
	var raw struct {
		Simkl flexInt `json:"simkl"`
		IMDB  string  `json:"imdb"`
		TMDB  flexInt `json:"tmdb"`
		TVDB  flexInt `json:"tvdb"`
		Trakt flexInt `json:"trakt"`
		Slug  string  `json:"slug"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.Simkl = int(raw.Simkl)
	s.IMDB = raw.IMDB
	s.TMDB = int(raw.TMDB)
	s.TVDB = int(raw.TVDB)
	s.Trakt = int(raw.Trakt)
	s.Slug = raw.Slug
	return nil
}

// NewSimklClient creates a new Simkl client.
func NewSimklClient(cfg config.Simkl) *SimklClient {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second

	return &SimklClient{
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		client:       &http.Client{Timeout: timeout},
		redirectClient: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		baseURL:     strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// appParams are the three URL parameters every Simkl request must carry.
func (s *SimklClient) appParams() url.Values {
	params := url.Values{}
	params.Set("client_id", s.clientID)
	params.Set("app-name", simklAppName)
	params.Set("app-version", simklAppVersion)
	return params
}

// addHeaders applies the identification headers Simkl expects.
func (s *SimklClient) addHeaders(req *http.Request) {
	req.Header.Set("User-Agent", simklUserAgent)
	req.Header.Set("Accept", "application/json")
}

// SearchMovie returns the Simkl record for a TMDB id.
//
// Simkl has no read endpoint that takes an external id: /movies/{id} only
// accepts a Simkl id. GET /redirect?tmdb=...&type=movie answers with a 301 whose
// Location path holds the Simkl id (`https://simkl.com/movies/53992/the-matrix`),
// so the flow is resolve-then-fetch. An id Simkl cannot resolve redirects to the
// bare simkl.com root; that is a healthy "no match" and returns (nil, nil).
func (s *SimklClient) SearchMovie(ctx context.Context, tmdbID int) (*SimklMovie, error) {
	simklID, err := s.resolveSimklMovieID(ctx, tmdbID)
	if err != nil {
		return nil, err
	}
	if simklID == 0 {
		return nil, nil
	}

	params := s.appParams()
	params.Set("extended", "full")

	endpoint := fmt.Sprintf("%s/movies/%d?%s", s.baseURL, simklID, params.Encode())

	body, err := s.get(ctx, endpoint)
	if err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(string(body))
	// Simkl returns an empty array for an id it no longer holds.
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}

	var movie SimklMovie
	if err := json.Unmarshal(body, &movie); err != nil {
		return nil, fmt.Errorf("decode simkl: %w", err)
	}

	return &movie, nil
}

// resolveSimklMovieID turns a TMDB id into a Simkl id via GET /redirect.
func (s *SimklClient) resolveSimklMovieID(ctx context.Context, tmdbID int) (int, error) {
	s.rateLimiter.wait()

	params := s.appParams()
	params.Set("to", "simkl")
	params.Set("tmdb", fmt.Sprintf("%d", tmdbID))
	// Required alongside tmdb: TMDB ids are ambiguous across movies and shows.
	params.Set("type", "movie")

	endpoint := s.baseURL + "/redirect?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("create simkl request: %w", err)
	}
	s.addHeaders(req)

	resp, err := s.redirectClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("simkl request: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect:
	case http.StatusNotFound:
		// No Simkl record for this id. Not a credential problem, so it must not
		// consume the provider's key/cooldown bookkeeping.
		return 0, nil
	default:
		// A rejected credential surfaces HERE, on the redirect, before the movie
		// fetch is ever attempted. Handling it only in get() left the actionable
		// explanation unreachable and made a config problem look like a code bug.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, simklErrorBodyLimit))
		if hint := simklCredentialError(resp.StatusCode, body); hint != nil {
			return 0, hint
		}
		return 0, &providerStatusError{provider: "simkl", code: resp.StatusCode}
	}

	return simklMovieIDFromLocation(resp.Header.Get("Location")), nil
}

// simklMovieIDFromLocation parses "/movies/{id}/..." out of a Simkl redirect
// Location. Anything else (the bare site root, /tv/, /anime/) yields 0.
func simklMovieIDFromLocation(location string) int {
	if location == "" {
		return 0
	}
	parsed, err := url.Parse(location)
	if err != nil {
		return 0
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "movies" {
		return 0
	}
	id, err := strconv.Atoi(parts[1])
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// get performs one rate-limited GET and returns the raw 200 body.
// simklErrorBodyLimit bounds how much of a failed response is read. Simkl's error
// payloads are tiny; an unbounded read on a misbehaving endpoint is not.
const simklErrorBodyLimit = 4096

// simklCredentialError recognises the payload Simkl returns when the configured value is
// not a valid Simkl application key, and returns an error naming the fix. It returns nil
// when the body is not a credential rejection, so callers can fall through to a generic
// status error.
//
// This exists because the same mistake is easy to repeat: reusing another provider's
// client id is not detectable from the request, only from this response.
func simklCredentialError(code int, body []byte) error {
	if !strings.Contains(string(body), "client_id_failed") {
		return nil
	}
	return fmt.Errorf(
		"simkl rejected the credential (client_id_failed): configure a Simkl app key "+
			"from simkl.com in simkl.client_id; it is not interchangeable with the Trakt client id: %w",
		&providerStatusError{provider: "simkl", code: code})
}

func (s *SimklClient) get(ctx context.Context, endpoint string) ([]byte, error) {
	s.rateLimiter.wait()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create simkl request: %w", err)
	}
	s.addHeaders(req)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("simkl request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// A rejected credential is an operator problem, not a code path, so say so
		// plainly: a bare "simkl status 412" sends whoever reads the log looking for
		// a bug in the request instead of at the configuration.
		if resp.StatusCode == http.StatusPreconditionFailed || resp.StatusCode == http.StatusUnauthorized {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, simklErrorBodyLimit))
			if hint := simklCredentialError(resp.StatusCode, body); hint != nil {
				return nil, hint
			}
			return nil, fmt.Errorf("simkl rejected the request (%d): %s: %w",
				resp.StatusCode, strings.TrimSpace(string(body)),
				&providerStatusError{provider: "simkl", code: resp.StatusCode})
		}
		return nil, &providerStatusError{provider: "simkl", code: resp.StatusCode}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read simkl: %w", err)
	}
	return body, nil
}

// ToMovie converts Simkl response to our Movie struct.
func (m *SimklMovie) ToMovie() *Movie {
	language := m.Language
	if language == "" {
		language = m.OriginalLanguage
	}

	movie := &Movie{
		CanonicalTitle: m.Title,
		OriginalTitle:  m.Title,
		Plot:           m.Overview,
		Tagline:        m.Tagline,
		Year:           m.Year,
		Runtime:        m.Runtime,
		Genres:         m.Genres,
		Language:       language,
		ReleaseDate:    m.Released,
	}

	if rating, votes := m.bestRating(); rating > 0 {
		// Only overwrite when a rating actually exists: formatting 0 into "0.0"
		// would replace a real score from another provider with a fake zero.
		movie.Rating = fmt.Sprintf("%.1f", rating)
		movie.ScoreIMDB = rating
		_ = votes
	}

	if m.IDs.TMDB > 0 {
		movie.TMDBID = m.IDs.TMDB
	}
	if m.IDs.IMDB != "" {
		movie.IMDBID = m.IDs.IMDB
	}

	return movie
}

// bestRating prefers the IMDb block, then Simkl's own, then any flat rating.
func (m *SimklMovie) bestRating() (float64, int) {
	if m.Ratings.IMDB.Rating > 0 {
		return m.Ratings.IMDB.Rating, m.Ratings.IMDB.Votes
	}
	if m.Ratings.Simkl.Rating > 0 {
		return m.Ratings.Simkl.Rating, m.Ratings.Simkl.Votes
	}
	if m.Rating > 0 {
		return m.Rating, m.Votes
	}
	return 0, 0
}
