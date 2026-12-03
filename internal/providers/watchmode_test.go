package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeWatchmode stands in for *metadata.WatchmodeClient.
type fakeWatchmode struct {
	get func(ctx context.Context, tmdbID int) (*metadata.WatchmodeResponse, error)
}

func (f *fakeWatchmode) SearchByTMDBID(ctx context.Context, tmdbID int) (*metadata.WatchmodeResponse, error) {
	if f.get == nil {
		return nil, errors.New("fakeWatchmode: unexpected SearchByTMDBID call")
	}
	return f.get(ctx, tmdbID)
}

func newTestWatchmode(t *testing.T, fake *fakeWatchmode, health healthFunc) *WatchmodeProvider {
	t.Helper()
	p, err := NewWatchmodeProvider(fake, health)
	if err != nil {
		t.Fatalf("NewWatchmodeProvider: %v", err)
	}
	return p
}

func TestNewWatchmodeProviderRejectsNilClient(t *testing.T) {
	if _, err := NewWatchmodeProvider(nil, nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestWatchmodeIdentityAndCapabilities(t *testing.T) {
	p := newTestWatchmode(t, &fakeWatchmode{}, nil)
	if id := p.Identity(); id.ID != ProviderWatchmode || id.Kind != provider.KindAvailability {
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

func TestWatchmodeAvailability(t *testing.T) {
	tests := []struct {
		name      string
		ref       provider.Ref
		fake      *fakeWatchmode
		wantCount int
		wantErr   string
		check     func(t *testing.T, got []provider.Availability)
	}{
		{
			name: "a ref with no tmdb id cannot be asked about",
			ref:  provider.Ref{IMDbID: "tt0133093"},
			fake: &fakeWatchmode{},
		},
		{
			name: "a title watchmode does not hold yields no offers",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeWatchmode{get: func(context.Context, int) (*metadata.WatchmodeResponse, error) { return nil, nil }},
		},
		{
			name: "a response without sources yields no offers",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeWatchmode{get: func(context.Context, int) (*metadata.WatchmodeResponse, error) {
				return &metadata.WatchmodeResponse{Title: "The Matrix"}, nil
			}},
		},
		{
			name: "a rejected api key is a real failure",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeWatchmode{get: func(context.Context, int) (*metadata.WatchmodeResponse, error) {
				return nil, errors.New("watchmode status 401")
			}},
			wantErr: "watchmode: availability",
		},
		{
			name: "offers are mapped with region, type, price and url",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeWatchmode{get: func(context.Context, int) (*metadata.WatchmodeResponse, error) {
				return &metadata.WatchmodeResponse{
					Title: "The Matrix",
					Sources: []metadata.WatchmodeSource{
						{SourceName: "netflix", Name: "Netflix", Type: "sub", Region: "US", WebURL: "https://example.test/n", Price: "0.00"},
						{SourceName: "apple", Type: "buy", Region: "US", WebURL: "https://example.test/a", Price: "$3.99"},
						// No name and no slug: there is nothing to show a viewer, so this offer
						// must be dropped rather than emitted as a nameless row.
						{SourceName: "", Name: "", Type: "free", Region: "US"},
					},
				}, nil
			}},
			wantCount: 2,
			check: func(t *testing.T, got []provider.Availability) {
				if got[0].ProviderName != "Netflix" || got[0].OfferType != "sub" || got[0].Region != "US" {
					t.Fatalf("unexpected first offer: %+v", got[0])
				}
				if got[0].URL != "https://example.test/n" {
					t.Errorf("url was not mapped: %+v", got[0])
				}
				// The second offer has no Name, so the service slug is used rather than
				// dropping an otherwise usable offer.
				if got[1].ProviderName != "apple" {
					t.Errorf("expected the slug fallback, got %q", got[1].ProviderName)
				}
				if got[1].Price != 3.99 {
					t.Errorf("expected the currency prefix to be stripped, got %v", got[1].Price)
				}
				if got[1].Currency != "" {
					t.Errorf("currency must not be invented: %q", got[1].Currency)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestWatchmode(t, test.fake, nil)
			got, err := p.Availability(context.Background(), test.ref)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
			if test.check != nil && err == nil {
				test.check(t, got)
			}
		})
	}
}

func TestWatchmodeHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestWatchmode(t, &fakeWatchmode{}, nil)
	if _, err := p.Availability(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("availability did not honour the cancelled context: %v", err)
	}
}

func TestParsePrice(t *testing.T) {
	tests := []struct {
		in   string
		want float64
	}{
		{"2.99", 2.99},
		{"$3.99", 3.99},
		{" £1.50 ", 1.5},
		{"", 0},
		{"N/A", 0},
		{"free", 0},
	}
	for _, test := range tests {
		if got := parsePrice(test.in); got != test.want {
			t.Errorf("parsePrice(%q) = %v, want %v", test.in, got, test.want)
		}
	}
}

func TestWatchmodeHealthReportsDormantReason(t *testing.T) {
	p := newTestWatchmode(t, &fakeWatchmode{}, nil)
	p.reason = "registered disabled: watchmode.api_key is empty"
	got := p.Health(context.Background())
	if got.State != provider.HealthDisabled || !strings.Contains(got.Reason, "watchmode.api_key") {
		t.Fatalf("expected the dormant reason, got %+v", got)
	}
}
