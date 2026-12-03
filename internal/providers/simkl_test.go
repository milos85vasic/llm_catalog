package providers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fakeSimkl stands in for *metadata.SimklClient.
type fakeSimkl struct {
	get func(ctx context.Context, tmdbID int) (*metadata.SimklMovie, error)
}

func (f *fakeSimkl) SearchMovie(ctx context.Context, tmdbID int) (*metadata.SimklMovie, error) {
	if f.get == nil {
		return nil, errors.New("fakeSimkl: unexpected SearchMovie call")
	}
	return f.get(ctx, tmdbID)
}

func newTestSimkl(t *testing.T, fake *fakeSimkl, health healthFunc) *SimklProvider {
	t.Helper()
	p, err := NewSimklProvider(fake, health)
	if err != nil {
		t.Fatalf("NewSimklProvider: %v", err)
	}
	return p
}

func TestNewSimklProviderRejectsNilClient(t *testing.T) {
	if _, err := NewSimklProvider(nil, nil); err == nil {
		t.Fatal("expected an error for a nil client, got nil")
	}
}

func TestSimklIdentityAndCapabilities(t *testing.T) {
	p := newTestSimkl(t, &fakeSimkl{}, nil)
	if id := p.Identity(); id.ID != ProviderSimkl || id.Kind != provider.KindAvailability {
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

// TestSimklStartsDormantWithAnActionableReason is the contract that keeps the known
// client_id_failed trap from reaching a scan: the provider is off at construction, and
// the reason names the mistake and the exact fix.
func TestSimklStartsDormantWithAnActionableReason(t *testing.T) {
	p := newTestSimkl(t, &fakeSimkl{}, nil)
	got := p.Health(context.Background())
	if got.State != provider.HealthDisabled {
		t.Fatalf("simkl must report disabled before anything observes it: %+v", got)
	}
	for _, want := range []string{"client_id", "Trakt", "412", "simkl.com/oauth"} {
		if !strings.Contains(got.Reason, want) {
			t.Errorf("the reason must mention %q so an operator can act on it: %q", want, got.Reason)
		}
	}
}

func TestSimklAvailability(t *testing.T) {
	tests := []struct {
		name      string
		ref       provider.Ref
		fake      *fakeSimkl
		wantCount int
		wantErr   string
		errText   string
	}{
		{
			name: "a ref with no tmdb id cannot be asked about",
			ref:  provider.Ref{IMDbID: "tt0133093"},
			fake: &fakeSimkl{},
		},
		{
			name: "an id simkl cannot resolve yields no offers",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeSimkl{get: func(context.Context, int) (*metadata.SimklMovie, error) { return nil, nil }},
		},
		{
			name: "a 404 is an empty answer",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeSimkl{get: func(context.Context, int) (*metadata.SimklMovie, error) {
				return nil, errors.New("simkl status 404")
			}},
		},
		{
			name: "a resolved movie contributes no offers",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeSimkl{get: func(context.Context, int) (*metadata.SimklMovie, error) {
				return &metadata.SimklMovie{Title: "The Matrix", Year: 1999}, nil
			}},
		},
		{
			name: "the client_id_failed rejection keeps its operator instructions verbatim",
			ref:  provider.Ref{TMDBID: 603},
			fake: &fakeSimkl{get: func(context.Context, int) (*metadata.SimklMovie, error) {
				return nil, errors.New(`simkl rejected the credential (client_id_failed): configure a Simkl app key from simkl.com in simkl.client_id; it is not interchangeable with the Trakt client id: simkl status 412`)
			}},
			wantErr: "simkl: availability",
			errText: "not interchangeable with the Trakt client id",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := newTestSimkl(t, test.fake, nil)
			got, err := p.Availability(context.Background(), test.ref)
			assertOutcome(t, got, err, test.wantCount, test.wantErr)
			if test.errText != "" && !strings.Contains(err.Error(), test.errText) {
				t.Fatalf("the actionable part of the upstream error was lost: %v", err)
			}
		})
	}
}

func TestSimklHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := newTestSimkl(t, &fakeSimkl{}, nil)
	if _, err := p.Availability(ctx, provider.Ref{TMDBID: 603}); !errors.Is(err, context.Canceled) {
		t.Fatalf("availability did not honour the cancelled context: %v", err)
	}
}

// TestSimklLiveObservationWinsOverTheDormantReason proves the reason is a fallback: once
// an operator enables the provider and something observes it, the observation is reported
// instead of the registration-time guess.
func TestSimklLiveObservationWinsOverTheDormantReason(t *testing.T) {
	p := newTestSimkl(t, &fakeSimkl{}, func(context.Context) provider.Health {
		return provider.Health{State: provider.HealthHealthy}
	})
	if got := p.Health(context.Background()); got.State != provider.HealthHealthy {
		t.Fatalf("a live observation must win over the dormant reason: %+v", got)
	}
}
