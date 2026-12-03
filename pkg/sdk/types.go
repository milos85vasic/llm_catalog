package sdk

// This file mirrors the service's JSON contract. Field names and types are duplicated
// from internal/api/v1 deliberately: the SDK must not import the server, or an external
// consumer would inherit gin and the entire server dependency graph. The tests keep the
// two in agreement by exercising the real handlers.

// Health is the response of GET /health.
type Health struct {
	Status string `json:"status"`
}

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
	ID                  int64         `json:"id"`
	CanonicalTitle      string        `json:"canonical_title"`
	OriginalTitle       string        `json:"original_title"`
	Year                int           `json:"year"`
	TMDBID              int           `json:"tmdb_id"`
	IMDBID              string        `json:"imdb_id"`
	Plot                string        `json:"plot"`
	Tagline             string        `json:"tagline"`
	Language            string        `json:"language"`
	OriginCountry       []string      `json:"origin_country"`
	Genres              []string      `json:"genres"`
	Keywords            []string      `json:"keywords"`
	Cast                []CastMember  `json:"cast"`
	Crew                []CrewMember  `json:"crew"`
	Actors              string        `json:"actors"`
	ScoreIMDB           float64       `json:"score_imdb"`
	ScoreRottenTomatoes int           `json:"score_rotten_tomatoes"`
	ScoreMetacritic     int           `json:"score_metacritic"`
	ScoreTMDb           float64       `json:"score_tmdb"`
	Runtime             int           `json:"runtime"`
	Certification       string        `json:"certification"`
	PosterPath          string        `json:"poster_path"`
	BackdropPath        string        `json:"backdrop_path"`
	LogoPath            string        `json:"logo_path"`
	ClearartPath        string        `json:"clearart_path"`
	DiscartPath         string        `json:"discart_path"`
	ReleaseDate         string        `json:"release_date"`
	TotalVersions       int           `json:"total_versions"`
	EnrichmentStatus    string        `json:"enrichment_status"`
	EnrichmentVersion   int           `json:"enrichment_version"`
	LastEnrichedAt      string        `json:"last_enriched_at"`
	EnrichmentSources   []string      `json:"enrichment_sources"`
	Versions            []Version     `json:"versions"`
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
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Version      string           `json:"version"`
	Kind         string           `json:"kind"`
	Capabilities []string         `json:"capabilities"`
	Enabled      bool             `json:"enabled"`
	Priority     int              `json:"priority"`
	Source       string           `json:"source"`
	Health       ProviderHealth   `json:"health"`
}

// ProviderList is the envelope of GET /api/v1/providers.
type ProviderList struct {
	Providers []Provider `json:"providers"`
}
