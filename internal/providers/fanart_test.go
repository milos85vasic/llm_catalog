package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeFanart stands in for *metadata.FanartClient.
type fakeFanart struct {
	get func(ctx context.Context, tmdbID int) (*metadata.FanartResponse, error)
}

func (f *fakeFanart) GetMovieArt(ctx context.Context, tmdbID int) (*metadata.FanartResponse, error) {
	if f.get == nil {
		return nil, errors.New("fakeFanart: unexpected GetMovieArt call")
	}
	return f.get(ctx, tmdbID)
}

func newTestFanart(t *testing.T, fake *fakeFanart, health healthFunc) *FanartProvider {
	t.Helper()
	p, err := NewFanartProvider(fake, health)
	if err != nil {
		t.Fatalf("NewFanartProvider: %v", err)
	}
	return p
}

func TestNewFanartProviderRejectsNilClient(t *testing.T) {
	if _, err := NewFanartProvider(nil, nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestFanartIdentityAndCapabilities(t *testing.T) {
	p := newTestFanart(t, &fakeFanart{}, nil)
	if id := p.Identity(); id.ID != ProviderFanart || id.Kind != provider.KindArtwork {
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

func TestFanartArtwork(t *testing.T) {
	tests := []struct {
		name      string
		ref       provider.Ref
		fake      *fakeFanart
		wantCount int
		wantErr   string
		check     func(t *testing.T, got []provider.Artwork)
	}{
		{
			name: "a ref with no tmdb id cannot be asked about",
			ref:  provider.Ref{IMDbID: "tt0133093"},
			fake: &fakeFanart{},
		},
		{
			name: "a title fanart does not hold yields nothing",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeFanart{get: func(context.Context, int) (*metadata.FanartResponse, error) { return nil, nil }},
		},
		{
			name: "a 404 is an empty answer",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeFanart{get: func(context.Context, int) (*metadata.FanartResponse, error) {
				return nil, errors.New("fanart status 404")
			}},
		},
		{
			name: "a rejected api key is a real failure",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeFanart{get: func(context.Context, int) (*metadata.FanartResponse, error) {
				return nil, errors.New("fanart status 401")
			}},
			wantErr: "fanart: artwork",
		},
		{
			name: "every collection is mapped in a fixed order",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeFanart{get: func(context.Context, int) (*metadata.FanartResponse, error) {
				return &metadata.FanartResponse{
					MoviePoster:     []metadata.FanartImage{{URL: "https://example.test/poster.jpg", Lang: "en", Width: 1000, Height: 1500}},
					MovieBackground: []metadata.FanartImage{{URL: "https://example.test/backdrop.jpg", Lang: "", Width: 1920, Height: 1080}},
					HDMovieLogo:     []metadata.FanartImage{{URL: "https://example.test/logo.png", Lang: "en"}},
					MovieArt:        []metadata.FanartImage{{URL: "https://example.test/clearart.png", Lang: "en"}},
					MovieBanner:     []metadata.FanartImage{{URL: "https://example.test/banner.jpg"}},
					MovieDisc:       []metadata.FanartImage{{URL: "https://example.test/disc.png"}},
					MovieThumb:      []metadata.FanartImage{{URL: ""}},
				}, nil
			}},
			wantCount: 6,
			check: func(t *testing.T, got []provider.Artwork) {
				wantKinds := []string{"poster", "backdrop", "logo", "clearart", "banner", "disc"}
				for i, want := range wantKinds {
					if got[i].Type != want {
						t.Errorf("position %d: expected type %q, got %q", i, want, got[i].Type)
					}
				}
				if got[0].Width != 1000 || got[0].Height != 1500 || got[0].Language != "en" {
					t.Errorf("image metadata was not mapped: %+v", got[0])
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestFanart(t, test.fake, nil)
			got, err := p.Artwork(context.Background(), test.ref)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
			if test.check != nil && err == nil {
				test.check(t, got)
			}
		})
	}
}

func TestFanartHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestFanart(t, &fakeFanart{}, nil)
	if _, err := p.Artwork(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("artwork did not honour the cancelled context: %v", err)
	}
}

func TestFanartHealthReportsDormantReason(t *testing.T) {
	p := newTestFanart(t, &fakeFanart{}, nil)
	p.reason = "registered disabled: fanart_tv.api_key is empty"
	got := p.Health(context.Background())
	if got.State != provider.HealthDisabled || !strings.Contains(got.Reason, "fanart_tv.api_key") {
		t.Fatalf("expected the dormant reason, got %+v", got)
	}
}
