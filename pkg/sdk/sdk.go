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
	"strconv"
	"strings"
	"time"
)

// Package sdk is a typed Go client for the movie catalogue HTTP API.
//
// It exists so callers do not hand-roll HTTP, JSON and error handling against a
// service whose contract is described only in prose. It doubles as executable
// documentation: every public endpoint has a method here, and the tests exercise each
// one against a real handler.
//
// It depends only on the standard library and pkg/provider, so importing it never drags
// a web framework or this service's internals into another module.
//
// The response types live in types.go; they are duplicated from the server's structs
// on purpose, and the tests keep the two in agreement by exercising real handlers.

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

// Health is the response of GET /health.
type Health struct {
	Status string `json:"status"`
}

// Health reports service liveness.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	var out Health
	if err := c.do(ctx, http.MethodGet, "/health", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// This file mirrors the service's JSON contract. Field names and types are duplicated
// from internal/api/v1 deliberately: the SDK must not import the server, or an external
// consumer would inherit gin and the entire server dependency graph. The tests keep the
// two in agreement by exercising the real handlers.

// CatalogStats is the response of GET /api/v1/stats.
type CatalogStats struct {
	MovieCount         int `json:"movie_count"`
	VersionCount       int `json:"version_count"`
	CompleteMovies     int `json:"complete_movies"`
	IncompleteMovies   int `json:"incomplete_movies"`
	CompleteVersions   int `json:"complete_versions"`
	IncompleteVersions int `json:"incomplete_versions"`
	MissingCovers      int `json:"missing_covers"`
	MissingPosters     int `json:"missing_posters"`
	APIKeysConfigured  int `json:"api_keys_configured"`
}

// MovieListItem is one entry in GET /api/v1/movies.
type MovieListItem struct {
	ID                  int64   `json:"id"`
	CanonicalTitle      string  `json:"canonical_title"`
	Year                int     `json:"year"`
	TMDBID              int     `json:"tmdb_id"`
	IMDBID              string  `json:"imdb_id"`
	Plot                string  `json:"plot"`
	PosterPath          string  `json:"poster_path"`
	BackdropPath        string  `json:"backdrop_path"`
	ScoreIMDB           float64 `json:"score_imdb"`
	ScoreRottenTomatoes int     `json:"score_rotten_tomatoes"`
	ScoreMetacritic     int     `json:"score_metacritic"`
	TotalVersions       int     `json:"total_versions"`
	EnrichmentStatus    string  `json:"enrichment_status"`
}

// MovieList is the paginated envelope of GET /api/v1/movies and GET /api/v1/search.
type MovieList struct {
	Movies []MovieListItem `json:"movies"`
	Count  int             `json:"count"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
	Query  string          `json:"query"`
}

// CastMember is one cast entry of a movie detail.
type CastMember struct {
	Name        string `json:"name"`
	Character   string `json:"character"`
	Order       int    `json:"order"`
	ProfilePath string `json:"profile_path"`
}

// CrewMember is one crew entry of a movie detail.
type CrewMember struct {
	Name        string `json:"name"`
	Department  string `json:"department"`
	Job         string `json:"job"`
	ProfilePath string `json:"profile_path"`
}

// MovieDetail is the response of GET /api/v1/movies/{id}.
type MovieDetail struct {
	ID                  int64        `json:"id"`
	CanonicalTitle      string       `json:"canonical_title"`
	OriginalTitle       string       `json:"original_title"`
	Year                int          `json:"year"`
	TMDBID              int          `json:"tmdb_id"`
	IMDBID              string       `json:"imdb_id"`
	Plot                string       `json:"plot"`
	Tagline             string       `json:"tagline"`
	Language            string       `json:"language"`
	OriginCountry       []string     `json:"origin_country"`
	Genres              []string     `json:"genres"`
	Keywords            []string     `json:"keywords"`
	Cast                []CastMember `json:"cast"`
	Crew                []CrewMember `json:"crew"`
	Actors              string       `json:"actors"`
	ScoreIMDB           float64      `json:"score_imdb"`
	ScoreRottenTomatoes int          `json:"score_rotten_tomatoes"`
	ScoreMetacritic     int          `json:"score_metacritic"`
	ScoreTMDb           float64      `json:"score_tmdb"`
	Runtime             int          `json:"runtime"`
	Certification       string       `json:"certification"`
	PosterPath          string       `json:"poster_path"`
	BackdropPath        string       `json:"backdrop_path"`
	LogoPath            string       `json:"logo_path"`
	ClearartPath        string       `json:"clearart_path"`
	DiscartPath         string       `json:"discart_path"`
	ReleaseDate         string       `json:"release_date"`
	TotalVersions       int          `json:"total_versions"`
	EnrichmentStatus    string       `json:"enrichment_status"`
	EnrichmentVersion   int          `json:"enrichment_version"`
	LastEnrichedAt      string       `json:"last_enriched_at"`
	EnrichmentSources   []string     `json:"enrichment_sources"`
	Versions            []Version    `json:"versions"`
}

// Version is one physical copy of a movie.
type Version struct {
	ID                int64   `json:"id"`
	MovieID           int64   `json:"movie_id"`
	EndpointID        string  `json:"endpoint_id"`
	DirectoryPath     string  `json:"directory_path"`
	FilePath          string  `json:"file_path"`
	RemoteURL         string  `json:"remote_url"`
	Quality           string  `json:"quality"`
	QualityLabel      string  `json:"quality_label"`
	QualityScore      int     `json:"quality_score"`
	SubtitleLanguages string  `json:"subtitle_languages"`
	CoverPath         string  `json:"cover_path"`
	ThumbnailLowPath  string  `json:"thumbnail_low_path"`
	ThumbnailHighPath string  `json:"thumbnail_high_path"`
	FramePaths        string  `json:"frame_paths"`
	VideoCodec        string  `json:"video_codec"`
	VideoProfile      string  `json:"video_profile"`
	VideoBitrate      int64   `json:"video_bitrate"`
	VideoFramerate    float64 `json:"video_framerate"`
	VideoResolution   string  `json:"video_resolution"`
	VideoHDR          string  `json:"video_hdr"`
	ContainerFormat   string  `json:"container_format"`
	OverallBitrate    int64   `json:"overall_bitrate"`
	DurationSeconds   float64 `json:"duration_seconds"`
	Fingerprint       string  `json:"fingerprint"`
	ProcessingStatus  string  `json:"processing_status"`
	AnalyzedAt        *string `json:"analyzed_at"`
}

// VersionList is the envelope of GET /api/v1/movies/{id}/versions.
type VersionList struct {
	Versions []Version `json:"versions"`
	Count    int       `json:"count"`
}

// Stream is one audio or video stream inside a version.
type Stream struct {
	Index           int     `json:"index"`
	StreamType      string  `json:"stream_type"`
	CodecName       string  `json:"codec_name"`
	CodecLongName   string  `json:"codec_long_name"`
	Profile         string  `json:"profile"`
	Level           string  `json:"level"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	Bitrate         int64   `json:"bitrate"`
	Framerate       float64 `json:"framerate"`
	Channels        int     `json:"channels"`
	ChannelLayout   string  `json:"channel_layout"`
	SampleRate      int     `json:"sample_rate"`
	Language        string  `json:"language"`
	Title           string  `json:"title"`
	DefaultTrack    bool    `json:"default_track"`
	ForcedTrack     bool    `json:"forced_track"`
	HearingImpaired bool    `json:"hearing_impaired"`
	PixFmt          string  `json:"pix_fmt"`
	ColorSpace      string  `json:"color_space"`
	ColorPrimaries  string  `json:"color_primaries"`
	ColorTransfer   string  `json:"color_transfer"`
	HDRType         string  `json:"hdr_type"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// StreamList is the envelope of GET /api/v1/versions/{id}/streams.
type StreamList struct {
	Streams []Stream `json:"streams"`
	Count   int      `json:"count"`
}

// ProviderHealth is a provider's own report, including why it is not usable.
type ProviderHealth struct {
	State      string  `json:"state"`
	Reason     string  `json:"reason"`
	RetryAfter *string `json:"retry_after"`
}

// Provider is the response of GET /api/v1/providers and GET /api/v1/providers/{id}.
//
// Enabled is the operator switch; Health is what the provider reports. They are separate
// facts: a disabled provider with rejected credentials shows both.
type Provider struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Version      string         `json:"version"`
	Kind         string         `json:"kind"`
	Capabilities []string       `json:"capabilities"`
	Enabled      bool           `json:"enabled"`
	Priority     int            `json:"priority"`
	Source       string         `json:"source"`
	Health       ProviderHealth `json:"health"`
}

// ProviderList is the envelope of GET /api/v1/providers.
type ProviderList struct {
	Providers []Provider `json:"providers"`
}

// Movies exposes the movie-related endpoints.
func (c *Client) Movies() *MoviesService { return &MoviesService{client: c} }

// MoviesService groups the movie endpoints.
type MoviesService struct{ client *Client }

// ListOptions filters a movie listing.
type ListOptions struct {
	Limit  int
	Offset int
}

// List returns one page of the catalogue, ordered by title.
func (m *MoviesService) List(ctx context.Context, opts ListOptions) (*MovieList, error) {
	q := url.Values{}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Offset > 0 {
		q.Set("offset", strconv.Itoa(opts.Offset))
	}
	var out MovieList
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/movies", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get returns one movie with its versions. A missing id surfaces as a 404 *APIError;
// use IsNotFound to test for it.
func (m *MoviesService) Get(ctx context.Context, id int64) (*MovieDetail, error) {
	var out MovieDetail
	path := fmt.Sprintf("/api/v1/movies/%d", id)
	if err := m.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Versions returns every physical copy of a movie.
func (m *MoviesService) Versions(ctx context.Context, id int64) (*VersionList, error) {
	var out VersionList
	path := fmt.Sprintf("/api/v1/movies/%d/versions", id)
	if err := m.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Reprocess asks the service to re-enrich one movie.
//
// It is a mutation: the service returns 404 for an unknown id and 202/200 on acceptance.
func (m *MoviesService) Reprocess(ctx context.Context, id int64) error {
	path := fmt.Sprintf("/api/v1/movies/%d/reprocess", id)
	return m.client.do(ctx, http.MethodPost, path, nil, nil, nil)
}

// Search finds movies by title substring.
//
// The service rejects an empty query with 400, so that is checked here rather than
// sending a request that is guaranteed to fail.
func (m *MoviesService) Search(ctx context.Context, query string, limit int) (*MovieList, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("sdk: search needs a non-empty query")
	}
	q := url.Values{}
	q.Set("q", query)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out MovieList
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/search", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stats returns catalogue-wide counters.
func (m *MoviesService) Stats(ctx context.Context) (*CatalogStats, error) {
	var out CatalogStats
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/stats", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Versions exposes the version endpoints.
func (c *Client) Versions() *VersionsService { return &VersionsService{client: c} }

// VersionsService groups the version endpoints.
type VersionsService struct{ client *Client }

// Get returns one version.
func (v *VersionsService) Get(ctx context.Context, id int64) (*Version, error) {
	var out Version
	path := fmt.Sprintf("/api/v1/versions/%d", id)
	if err := v.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Streams returns the audio and video streams of a version.
func (v *VersionsService) Streams(ctx context.Context, id int64) (*StreamList, error) {
	var out StreamList
	path := fmt.Sprintf("/api/v1/versions/%d/streams", id)
	if err := v.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Providers exposes the provider inspection and configuration endpoints.
func (c *Client) Providers() *ProvidersService { return &ProvidersService{client: c} }

// ProvidersService groups the provider endpoints.
type ProvidersService struct{ client *Client }

// List returns every registered provider, including disabled ones.
func (p *ProvidersService) List(ctx context.Context) (*ProviderList, error) {
	var out ProviderList
	if err := p.client.do(ctx, http.MethodGet, "/api/v1/providers", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get returns one provider.
func (p *ProvidersService) Get(ctx context.Context, id string) (*Provider, error) {
	var out Provider
	path := "/api/v1/providers/" + url.PathEscape(id)
	if err := p.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProviderUpdate is the patch body for a provider. Nil fields are left unchanged.
type ProviderUpdate struct {
	Enabled  *bool `json:"enabled,omitempty"`
	Priority *int  `json:"priority,omitempty"`
}

// Update changes a provider's enabled state and/or priority, and returns the result.
func (p *ProvidersService) Update(ctx context.Context, id string, update ProviderUpdate) (*Provider, error) {
	if update.Enabled == nil && update.Priority == nil {
		return nil, fmt.Errorf("sdk: provider update needs enabled or priority")
	}
	var out Provider
	path := "/api/v1/providers/" + url.PathEscape(id)
	if err := p.client.do(ctx, http.MethodPatch, path, nil, update, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Assets exposes the image endpoints.
func (c *Client) Assets() *AssetsService { return &AssetsService{client: c} }

// AssetsService builds and fetches artwork links.
type AssetsService struct{ client *Client }

// CoverURL returns the URL of a movie's cover image.
//
// The prefix is /api/v1: the cover route lives under the versioned group. An earlier
// build of this SDK omitted it, and every cover request 404'd against a server that was
// serving the image perfectly well - which is the failure the live smoke test exists to
// catch, since httptest servers built from the same wrong assumption would agree with it.
func (a *AssetsService) CoverURL(movieID int64) string {
	return fmt.Sprintf("%s/api/v1/covers/%d", strings.TrimRight(a.client.BaseURL(), "/"), movieID)
}

// ArtworkURL returns the URL of a movie's artwork of the given type.
//
// The service serves three types only - "logo", "clearart" and "discart" - and answers 400
// for anything else. Posters and backdrops are not artwork here: they are the movie's
// poster_path/backdrop_path, fetched directly.
func (a *AssetsService) ArtworkURL(movieID int64, artType string) string {
	return fmt.Sprintf("%s/api/v1/artwork/%d/%s", strings.TrimRight(a.client.BaseURL(), "/"),
		movieID, url.PathEscape(artType))
}

// Fetch downloads an asset. It returns the bytes and the response Content-Type, and
// refuses to buffer an unbounded body.
//
// maxAssetBytes bounds the download: covering art is hundreds of kilobytes, so a response
// claiming to be gigabytes is a fault, not a picture.
const maxAssetBytes = 64 << 20

// Fetch downloads the image at rawURL.
func (a *AssetsService) Fetch(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("sdk: build asset request: %w", err)
	}
	resp, err := a.client.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("sdk: fetch asset: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", decodeAPIError(http.MethodGet, rawURL, resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("sdk: read asset: %w", err)
	}
	if len(body) > maxAssetBytes {
		return nil, "", fmt.Errorf("sdk: asset exceeds %d bytes", maxAssetBytes)
	}
	return body, resp.Header.Get("Content-Type"), nil
}
