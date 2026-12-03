package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeTrakt stands in for *metadata.TraktClient.
type fakeTrakt struct {
	get func(ctx context.Context, tmdbID int) (*metadata.TraktMovie, error)
}

func (f *fakeTrakt) GetMovie(ctx context.Context, tmdbID int) (*metadata.TraktMovie, error) {
	if f.get == nil {
		return nil, errors.New("fakeTrakt: unexpected GetMovie call")
	}
	return f.get(ctx, tmdbID)
}

func newTestTrakt(t *testing.T, fake *fakeTrakt, health healthFunc) *TraktProvider {
	t.Helper()
	p, err := NewTraktProvider(fake, health)
	if err != nil {
		t.Fatalf("NewTraktProvider: %v", err)
	}
	return p
}

func TestNewTraktProviderRejectsNilClient(t *testing.T) {
	if _, err := NewTraktProvider(nil, nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestTraktIdentityAndCapabilities(t *testing.T) {
	p := newTestTrakt(t, &fakeTrakt{}, nil)
	if id := p.Identity(); id.ID != ProviderTrakt || id.Kind != provider.KindAvailability {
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

func TestTraktAvailability(t *testing.T) {
	tests := []struct {
		name      string
		ref       provider.Ref
		fake      *fakeTrakt
		wantCount int
		wantErr   string
	}{
		{
			name:      "a ref with no tmdb id cannot be asked about",
			ref:       provider.Ref{IMDbID: "tt0133093"},
			fake:      &fakeTrakt{},
			wantCount: 0,
		},
		{
			name: "trakt has no record for the id",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTrakt{get: func(context.Context, int) (*metadata.TraktMovie, error) { return nil, nil }},
		},
		{
			name: "a 404 for the id is an empty answer",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTrakt{get: func(context.Context, int) (*metadata.TraktMovie, error) {
				return nil, errors.New("trakt status 404")
			}},
		},
		{
			name: "a rejected client id is a real failure",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTrakt{get: func(context.Context, int) (*metadata.TraktMovie, error) {
				return nil, errors.New("trakt status 401")
			}},
			wantErr: "trakt: availability",
		},
		{
			name: "a resolved movie contributes no offers rather than an error",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeTrakt{get: func(context.Context, int) (*metadata.TraktMovie, error) {
				return &metadata.TraktMovie{Title: "The Matrix", Year: 1999}, nil
			}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestTrakt(t, test.fake, nil)
			got, err := p.Availability(context.Background(), test.ref)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
		})
	}
}

func TestTraktPassesTheTmdbIDThrough(t *testing.T) {
	var asked int
	p := newTestTrakt(t, &fakeTrakt{get: func(_ context.Context, tmdbID int) (*metadata.TraktMovie, error) {
		asked = tmdbID
		return &metadata.TraktMovie{Title: "The Matrix"}, nil
	}}, nil)

	if _, err := p.Availability(context.Background(), provider.Ref{TMDBID: 603}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if asked != 603 {
		t.Fatalf("expected the tmdb id to be passed through, got %d", asked)
	}
}

func TestTraktHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestTrakt(t, &fakeTrakt{}, nil)
	if _, err := p.Availability(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("availability did not honour the cancelled context: %v", err)
	}
}

func TestTraktHealthDefaultsToUnknown(t *testing.T) {
	p := newTestTrakt(t, &fakeTrakt{}, nil)
	if got := p.Health(context.Background()); got.State != provider.HealthUnknown {
		t.Fatalf("expected unknown health, got %+v", got)
	}
	p.reason = "registered disabled: trakt.client_id is empty"
	if got := p.Health(context.Background()); got.State != provider.HealthDisabled || !strings.Contains(got.Reason, "trakt.client_id") {
		t.Fatalf("expected the dormant reason to be reported, got %+v", got)
	}
}
