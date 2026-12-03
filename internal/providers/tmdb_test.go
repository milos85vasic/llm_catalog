package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeTMDB stands in for *metadata.TMDBClient so every case below runs without a network
// call. Each method is optional: a nil function means "this test does not expect a call",
// and calling it fails the test instead of silently hitting the real client.
type fakeTMDB struct {
	search  func(ctx context.Context, title, year string) (*metadata.TMDBSearchResponse, error)
	details func(ctx context.Context, tmdbID int) (*metadata.TMDBDetails, error)
	images  func(ctx context.Context, tmdbID int) (*metadata.TMDBImagesResponse, error)
}

func (f *fakeTMDB) SearchMovie(ctx context.Context, title, year string) (*metadata.TMDBSearchResponse, error) {
	if f.search == nil {
		return nil, errors.New("fakeTMDB: unexpected SearchMovie call")
	}
	return f.search(ctx, title, year)
}

func (f *fakeTMDB) GetMovieDetails(ctx context.Context, tmdbID int) (*metadata.TMDBDetails, error) {
	if f.details == nil {
		return nil, errors.New("fakeTMDB: unexpected GetMovieDetails call")
	}
	return f.details(ctx, tmdbID)
}

func (f *fakeTMDB) GetImages(ctx context.Context, tmdbID int) (*metadata.TMDBImagesResponse, error) {
	if f.images == nil {
		return nil, errors.New("fakeTMDB: unexpected GetImages call")
	}
	return f.images(ctx, tmdbID)
}

// newTestTMDB builds an adapter over fake and fails the test if construction fails.
func newTestTMDB(t *testing.T, fake *fakeTMDB, imageBaseURL string, health healthFunc) *TMDBProvider {
	t.Helper()
	p, err := NewTMDBProvider(fake, imageBaseURL, health)
	if err != nil {
		t.Fatalf("NewTMDBProvider: %v", err)
	}
	return p
}

func TestNewTMDBProviderRejectsNilClient(t *testing.T) {
	if _, err := NewTMDBProvider(nil, "", nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestTMDBIdentityAndCapabilities(t *testing.T) {
	p := newTestTMDB(t, &fakeTMDB{}, "", nil)
	id := p.Identity()
	if id.ID != ProviderTMDB || id.Kind != provider.KindMetadata {
		t.Fatalf("unexpected identity: %+v", id)
	}
	caps := p.Capabilities()
	if len(caps) != 3 {
		t.Fatalf("expected 3 capabilities, got %v", caps)
	}
	for _, capability := range caps {
		if !provider.Implements(p, capability) {
			t.Errorf("declared capability %q is not implemented", capability)
		}
	}
	registry := provider.NewRegistry(nil)
	if err := registry.Register(p); err != nil {
		t.Fatalf("registering an honest provider must succeed: %v", err)
	}
}

func TestTMDBSearch(t *testing.T) {
	tests := []struct {
		name      string
		query     provider.Query
		fake      *fakeTMDB
		wantCount int
		wantErr   string
		check     func(t *testing.T, got []provider.Candidate)
	}{
		{
			name:      "blank title is not sent and yields nothing",
			query:     provider.Query{Title: "   "},
			fake:      &fakeTMDB{},
			wantCount: 0,
		},
		{
			name:  "tmdb miss is a healthy empty answer",
			query: provider.Query{Title: "unknown film", Year: 1999},
			fake: &fakeTMDB{search: func(context.Context, string, string) (*metadata.TMDBSearchResponse, error) {
				return &metadata.TMDBSearchResponse{TotalResults: 0}, nil
			}},
			wantCount: 0,
		},
		{
			name:  "not-found error is a healthy empty answer",
			query: provider.Query{Title: "unknown film"},
			fake: &fakeTMDB{search: func(context.Context, string, string) (*metadata.TMDBSearchResponse, error) {
				return nil, errors.New("not found: tmdb: no match")
			}},
			wantCount: 0,
		},
		{
			name:  "404 is a healthy empty answer",
			query: provider.Query{Title: "unknown film"},
			fake: &fakeTMDB{search: func(context.Context, string, string) (*metadata.TMDBSearchResponse, error) {
				return nil, errors.New("tmdb search status 404: not found")
			}},
			wantCount: 0,
		},
		{
			name:  "rejected api key is a real failure",
			query: provider.Query{Title: "The Matrix"},
			fake: &fakeTMDB{search: func(context.Context, string, string) (*metadata.TMDBSearchResponse, error) {
				return nil, errors.New("tmdb search status 401: Invalid API key")
			}},
			wantErr: "tmdb: search",
		},
		{
			name:  "server fault is a real failure",
			query: provider.Query{Title: "The Matrix"},
			fake: &fakeTMDB{search: func(context.Context, string, string) (*metadata.TMDBSearchResponse, error) {
				return nil, errors.New("tmdb search status 503: unavailable")
			}},
			wantErr: "tmdb: search",
		},
		{
			name:  "results are mapped including year and poster url",
			query: provider.Query{Title: "The Matrix", Year: 1999},
			fake: &fakeTMDB{search: func(_ context.Context, title, year string) (*metadata.TMDBSearchResponse, error) {
				if title != "The Matrix" || year != "1999" {
					return nil, errors.New("query was not passed through")
				}
				return &metadata.TMDBSearchResponse{Results: []metadata.TMDBMovie{{
					ID:          603,
					Title:       "The Matrix",
					ReleaseDate: "1999-03-30",
					Overview:    "A hacker learns the truth.",
					PosterPath:  "/poster.jpg",
					VoteAverage: 8.2,
				}}}, nil
			}},
			wantCount: 1,
			check: func(t *testing.T, got []provider.Candidate) {
				candidate := got[0]
				if candidate.TMDBID != 603 || candidate.Title != "The Matrix" {
					t.Fatalf("unexpected candidate: %+v", candidate)
				}
				if candidate.Year != 1999 {
					t.Errorf("release date was not reduced to a year: %d", candidate.Year)
				}
				if candidate.PosterURL != "https://image.tmdb.org/t/p/original/poster.jpg" {
					t.Errorf("unexpected poster url: %q", candidate.PosterURL)
				}
				if candidate.Score != 8.2 {
					t.Errorf("unexpected score: %v", candidate.Score)
				}
				if candidate.ProviderID != ProviderTMDB {
					t.Errorf("candidate does not name its provider: %+v", candidate)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestTMDB(t, test.fake, "https://image.tmdb.org/t/p", nil)
			got, err := p.Search(context.Background(), test.query)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
			if test.check != nil && err == nil {
				test.check(t, got)
			}
		})
	}
}

func TestTMDBDetails(t *testing.T) {
	tests := []struct {
		name    string
		ref     provider.Ref
		fake    *fakeTMDB
		wantNil bool
		wantErr string
		check   func(t *testing.T, record *provider.Record)
	}{
		{
			name:    "no tmdb id means nothing to ask",
			ref:     provider.Ref{Title: "The Matrix"},
			fake:    &fakeTMDB{},
			wantNil: true,
		},
		{
			name: "404 for a specific id is an empty answer",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTMDB{details: func(context.Context, int) (*metadata.TMDBDetails, error) {
				return nil, errors.New("tmdb details status 404: gone")
			}},
			wantNil: true,
		},
		{
			name: "network failure is a real error",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTMDB{details: func(context.Context, int) (*metadata.TMDBDetails, error) {
				return nil, errors.New("tmdb details request: dial tcp: timeout")
			}},
			wantErr: "tmdb: details",
		},
		{
			name: "details are mapped with genres and both urls",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTMDB{details: func(context.Context, int) (*metadata.TMDBDetails, error) {
				return &metadata.TMDBDetails{
					TMDBMovie: metadata.TMDBMovie{
						ID:            603,
						Title:         "The Matrix",
						OriginalTitle: "The Matrix",
						ReleaseDate:   "1999-03-30",
						Overview:      "A hacker learns the truth.",
						PosterPath:    "/poster.jpg",
						BackdropPath:  "/backdrop.jpg",
						VoteAverage:   8.2,
					},
					IMDBID:  "tt0133093",
					Runtime: 136,
					Genres:  []metadata.TMDBGenre{{ID: 28, Name: "Action"}, {ID: 878, Name: "Science Fiction"}},
				}, nil
			}},
			check: func(t *testing.T, record *provider.Record) {
				if record.IMDbID != "tt0133093" || record.Runtime != 136 || record.Year != 1999 {
					t.Fatalf("unexpected record: %+v", record)
				}
				if len(record.Genres) != 2 || record.Genres[1] != "Science Fiction" {
					t.Errorf("genres were not mapped in order: %v", record.Genres)
				}
				if record.BackdropURL != "https://image.tmdb.org/t/p/original/backdrop.jpg" {
					t.Errorf("unexpected backdrop url: %q", record.BackdropURL)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestTMDB(t, test.fake, "https://image.tmdb.org/t/p", nil)
			record, err := p.Details(context.Background(), test.ref)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("expected error containing %q, got %v", test.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if test.wantNil && record != nil {
				t.Fatalf("expected no record, got %+v", record)
			}
			if test.check != nil {
				test.check(t, record)
			}
		})
	}
}

func TestTMDBArtwork(t *testing.T) {
	p := newTestTMDB(t, &fakeTMDB{images: func(context.Context, int) (*metadata.TMDBImagesResponse, error) {
		return &metadata.TMDBImagesResponse{
			Posters: []metadata.TMDBImage{
				{FilePath: "/poster.jpg", Width: 2000, Height: 3000, ISO639_1: "en"},
				{FilePath: ""},
			},
			Backdrops: []metadata.TMDBImage{{FilePath: "/backdrop.jpg", Width: 3840, Height: 2160}},
			Logos:     []metadata.TMDBImage{{FilePath: "/logo.png", ISO639_1: "en"}},
		}, nil
	}}, "https://image.tmdb.org/t/p", nil)

	got, err := p.Artwork(context.Background(), provider.Ref{TMDBID: 603})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 usable images (the blank path is skipped), got %d: %+v", len(got), got)
	}
	if got[0].Type != "poster" || got[1].Type != "backdrop" || got[2].Type != "logo" {
		t.Errorf("unexpected artwork order: %+v", got)
	}
	if got[0].Language != "en" || got[0].Width != 2000 || got[0].Height != 3000 {
		t.Errorf("image metadata was not mapped: %+v", got[0])
	}
	if got[0].URL != "https://image.tmdb.org/t/p/original/poster.jpg" {
		t.Errorf("unexpected url: %q", got[0].URL)
	}
}

func TestTMDBArtworkMissIsEmpty(t *testing.T) {
	p := newTestTMDB(t, &fakeTMDB{images: func(context.Context, int) (*metadata.TMDBImagesResponse, error) {
		return nil, errors.New("tmdb images status 404: gone")
	}}, "https://image.tmdb.org/t/p", nil)

	got, err := p.Artwork(context.Background(), provider.Ref{TMDBID: 603})
	if err != nil {
		t.Fatalf("a 404 is an empty answer, not an error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no artwork, got %+v", got)
	}
}

func TestTMDBImageURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		path string
		want string
	}{
		{"absolute url passes through", "https://image.tmdb.org/t/p", "https://cdn.example/x.jpg", "https://cdn.example/x.jpg"},
		{"blank path yields nothing", "https://image.tmdb.org/t/p", "  ", ""},
		{"unset base yields nothing rather than a bare path", "", "/poster.jpg", ""},
		{"leading slash is added when missing", "https://image.tmdb.org/t/p/", "poster.jpg", "https://image.tmdb.org/t/p/original/poster.jpg"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestTMDB(t, &fakeTMDB{}, test.base, nil)
			if got := p.imageURL(test.path); got != test.want {
				t.Fatalf("imageURL(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}

func TestTMDBHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestTMDB(t, &fakeTMDB{}, "", nil)
	if _, err := p.Search(ctx, provider.Query{Title: "The Matrix"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("search did not honour the cancelled context: %v", err)
	}
	if _, err := p.Details(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("details did not honour the cancelled context: %v", err)
	}
	if _, err := p.Artwork(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("artwork did not honour the cancelled context: %v", err)
	}
}

func TestTMDBHealth(t *testing.T) {
	silent := newTestTMDB(t, &fakeTMDB{}, "", nil)
	if got := silent.Health(context.Background()); got.State != provider.HealthUnknown || got.Reason != "" {
		t.Fatalf("an unobserved provider must report unknown with no invented reason: %+v", got)
	}

	healthy := newTestTMDB(t, &fakeTMDB{}, "", func(context.Context) provider.Health {
		return provider.Health{State: provider.HealthHealthy}
	})
	if got := healthy.Health(context.Background()); got.State != provider.HealthHealthy {
		t.Fatalf("expected the observation to win: %+v", got)
	}

	authFailed := newTestTMDB(t, &fakeTMDB{}, "", func(context.Context) provider.Health {
		return provider.Health{State: provider.HealthAuthFailed}
	})
	got := authFailed.Health(context.Background())
	if got.State != provider.HealthAuthFailed || got.Reason == "" {
		t.Fatalf("an unusable state must carry a reason: %+v", got)
	}

	dormantProvider := newTestTMDB(t, &fakeTMDB{}, "", nil)
	dormantProvider.reason = "registered disabled: no key"
	if got := dormantProvider.Health(context.Background()); got.State != provider.HealthDisabled || got.Reason != "registered disabled: no key" {
		t.Fatalf("a dormant provider must report disabled with its reason: %+v", got)
	}

	unknown := newTestTMDB(t, &fakeTMDB{}, "", func(context.Context) provider.Health {
		return provider.Health{State: "melted"}
	})
	if got := unknown.Health(context.Background()); got.State != provider.HealthUnknown || !strings.Contains(got.Reason, "melted") {
		t.Fatalf("an unrecognised state must not be passed through: %+v", got)
	}
}

// assertOutcome centralises the empty-answer-versus-failure assertion every search test
// makes, so "empty slice and nil error" cannot drift into "empty slice and an error".
func assertOutcome[T any](t *testing.T, got []T, err error, wantCount int, wantErr string) {
	t.Helper()
	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("expected error containing %q, got %v", wantErr, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != wantCount {
		t.Fatalf("expected %d results, got %d: %+v", wantCount, len(got), got)
	}
}
