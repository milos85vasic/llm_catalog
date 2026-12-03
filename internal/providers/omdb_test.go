package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeOMDB stands in for *metadata.OMDBClient. A nil function records an unexpected call
// as an error so a test cannot silently reach the network.
type fakeOMDB struct {
	byTitle  func(ctx context.Context, title, year string) (*metadata.OMDBResponse, error)
	byIMDbID func(ctx context.Context, imdbID string) (*metadata.OMDBResponse, error)
}

func (f *fakeOMDB) SearchByTitle(ctx context.Context, title, year string) (*metadata.OMDBResponse, error) {
	if f.byTitle == nil {
		return nil, errors.New("fakeOMDB: unexpected SearchByTitle call")
	}
	return f.byTitle(ctx, title, year)
}

func (f *fakeOMDB) SearchByIMDBID(ctx context.Context, imdbID string) (*metadata.OMDBResponse, error) {
	if f.byIMDbID == nil {
		return nil, errors.New("fakeOMDB: unexpected SearchByIMDBID call")
	}
	return f.byIMDbID(ctx, imdbID)
}

func newTestOMDB(t *testing.T, fake *fakeOMDB, health healthFunc) *OMDBProvider {
	t.Helper()
	p, err := NewOMDBProvider(fake, health)
	if err != nil {
		t.Fatalf("NewOMDBProvider: %v", err)
	}
	return p
}

func TestNewOMDBProviderRejectsNilClient(t *testing.T) {
	if _, err := NewOMDBProvider(nil, nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestOMDBIdentityAndCapabilities(t *testing.T) {
	p := newTestOMDB(t, &fakeOMDB{}, nil)
	if id := p.Identity(); id.ID != ProviderOMDB || id.Kind != provider.KindMetadata {
		t.Fatalf("unexpected identity: %+v", id)
	}
	for _, capability := range p.Capabilities() {
		if !provider.Implements(p, capability) {
			t.Errorf("declared capability %q is not implemented", capability)
		}
	}
	if err := provider.NewRegistry(nil).Register(p); err != nil {
		t.Fatalf("registering an honest provider must succeed: %v", err)
	}
}

func TestOMDBSearch(t *testing.T) {
	matrix := &metadata.OMDBResponse{
		Title:      "The Matrix",
		Year:       "1999",
		ImdbID:     "tt0133093",
		ImdbRating: "8.7",
		Plot:       "A hacker learns the truth.",
		Poster:     "https://example.test/poster.jpg",
		Response:   "True",
	}

	tests := []struct {
		name      string
		query     provider.Query
		fake      *fakeOMDB
		wantCount int
		wantErr   string
		check     func(t *testing.T, got []provider.Candidate)
	}{
		{
			name:      "blank query is not sent",
			query:     provider.Query{Title: "  "},
			fake:      &fakeOMDB{},
			wantCount: 0,
		},
		{
			name:  "movie not found is a healthy empty answer",
			query: provider.Query{Title: "Nope"},
			fake: &fakeOMDB{byTitle: func(context.Context, string, string) (*metadata.OMDBResponse, error) {
				return nil, errors.New("not found: omdb: Movie not found!")
			}},
			wantCount: 0,
		},
		{
			name:  "invalid api key is a real failure and not masked as a miss",
			query: provider.Query{Title: "The Matrix"},
			fake: &fakeOMDB{byTitle: func(context.Context, string, string) (*metadata.OMDBResponse, error) {
				return nil, errors.New("omdb: Invalid API key!")
			}},
			wantErr: "omdb: search",
		},
		{
			name:  "title and year are passed through and the answer is mapped",
			query: provider.Query{Title: "The Matrix", Year: 1999},
			fake: &fakeOMDB{byTitle: func(_ context.Context, title, year string) (*metadata.OMDBResponse, error) {
				if title != "The Matrix" || year != "1999" {
					return nil, errors.New("query was not passed through")
				}
				return matrix, nil
			}},
			wantCount: 1,
			check: func(t *testing.T, got []provider.Candidate) {
				candidate := got[0]
				if candidate.IMDbID != "tt0133093" || candidate.Year != 1999 || candidate.Score != 8.7 {
					t.Fatalf("unexpected candidate: %+v", candidate)
				}
				if candidate.ProviderID != ProviderOMDB {
					t.Errorf("candidate does not name its provider: %+v", candidate)
				}
			},
		},
		{
			name:  "imdb id query uses the id endpoint",
			query: provider.Query{IMDbID: "tt0133093"},
			fake: &fakeOMDB{byIMDbID: func(_ context.Context, imdbID string) (*metadata.OMDBResponse, error) {
				if imdbID != "tt0133093" {
					return nil, errors.New("id was not passed through")
				}
				return matrix, nil
			}},
			wantCount: 1,
		},
		{
			name:  "series year range is reduced to its first year",
			query: provider.Query{Title: "The Sopranos"},
			fake: &fakeOMDB{byTitle: func(context.Context, string, string) (*metadata.OMDBResponse, error) {
				return &metadata.OMDBResponse{Title: "The Sopranos", Year: "1999–2007", ImdbID: "tt0141842"}, nil
			}},
			wantCount: 1,
			check: func(t *testing.T, got []provider.Candidate) {
				if got[0].Year != 1999 {
					t.Fatalf("expected year 1999 from the range, got %d", got[0].Year)
				}
			},
		},
		{
			name:  "an untitled answer produces no candidates",
			query: provider.Query{Title: "The Matrix"},
			fake: &fakeOMDB{byTitle: func(context.Context, string, string) (*metadata.OMDBResponse, error) {
				return &metadata.OMDBResponse{}, nil
			}},
			wantCount: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestOMDB(t, test.fake, nil)
			got, err := p.Search(context.Background(), test.query)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
			if test.check != nil && err == nil {
				test.check(t, got)
			}
		})
	}
}

func TestOMDBDetails(t *testing.T) {
	payload := &metadata.OMDBResponse{
		Title:      "The Matrix",
		Year:       "1999",
		Runtime:    "136 min",
		Genre:      "Action, Science Fiction",
		ImdbID:     "tt0133093",
		ImdbRating: "8.7",
		Plot:       "A hacker learns the truth.",
		Poster:     "https://example.test/poster.jpg",
		Response:   "True",
	}

	tests := []struct {
		name    string
		ref     provider.Ref
		fake    *fakeOMDB
		wantNil bool
		wantErr string
		check   func(t *testing.T, record *provider.Record)
	}{
		{
			name:    "a ref with no id and no title cannot be resolved",
			ref:     provider.Ref{TMDBID: 603},
			fake:    &fakeOMDB{},
			wantNil: true,
		},
		{
			name: "movie not found yields no record",
			ref:  provider.Ref{IMDbID: "tt0000000"},
			fake: &fakeOMDB{byIMDbID: func(context.Context, string) (*metadata.OMDBResponse, error) {
				return nil, errors.New("not found: omdb: Incorrect IMDb ID.")
			}},
			wantNil: true,
		},
		{
			name: "a rejected key is an error",
			ref:  provider.Ref{IMDbID: "tt0133093"},
			fake: &fakeOMDB{byIMDbID: func(context.Context, string) (*metadata.OMDBResponse, error) {
				return nil, errors.New("omdb: Invalid API key!")
			}},
			wantErr: "omdb: details",
		},
		{
			name: "details are mapped including runtime and rating",
			ref:  provider.Ref{IMDbID: "tt0133093"},
			fake: &fakeOMDB{byIMDbID: func(context.Context, string) (*metadata.OMDBResponse, error) { return payload, nil }},
			check: func(t *testing.T, record *provider.Record) {
				if record.Title != "The Matrix" || record.Year != 1999 || record.Runtime != 136 {
					t.Fatalf("unexpected record: %+v", record)
				}
				if record.Rating != 8.7 || record.IMDbID != "tt0133093" {
					t.Errorf("rating or id was not mapped: %+v", record)
				}
				if len(record.Genres) != 2 {
					t.Errorf("genres were not split by the client: %v", record.Genres)
				}
			},
		},
		{
			name: "a title-only ref falls back to the title endpoint",
			ref:  provider.Ref{Title: "The Matrix", Year: 1999},
			fake: &fakeOMDB{byTitle: func(_ context.Context, title, year string) (*metadata.OMDBResponse, error) {
				if title != "The Matrix" || year != "1999" {
					return nil, errors.New("title ref was not passed through")
				}
				return payload, nil
			}},
			check: func(t *testing.T, record *provider.Record) {
				if record.Title != "The Matrix" {
					t.Fatalf("unexpected record: %+v", record)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestOMDB(t, test.fake, nil)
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

func TestOMDBHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestOMDB(t, &fakeOMDB{}, nil)
	if _, err := p.Search(ctx, provider.Query{Title: "The Matrix"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("search did not honour the cancelled context: %v", err)
	}
	if _, err := p.Details(ctx, provider.Ref{IMDbID: "tt0133093"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("details did not honour the cancelled context: %v", err)
	}
}
