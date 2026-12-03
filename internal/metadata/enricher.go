package metadata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-catalog/internal/analyzer"
	"llm-catalog/internal/config"
	"llm-catalog/internal/db"
	"llm-catalog/internal/llm"
	"llm-catalog/internal/parser"
	"llm-catalog/pkg/provider"
)

// The provider ids this package asks the registry about.
//
// They are the stable ids internal/providers registers and the keys persisted operator
// overrides are stored under, so they must match internal/providers exactly. The same
// constants are used for the provider-state bookkeeping below, which used to spell the
// names inline in eight places.
const (
	// ProviderIDTMDB is the TMDB provider id.
	ProviderIDTMDB = "tmdb"
	// ProviderIDOMDB is the OMDb provider id.
	ProviderIDOMDB = "omdb"
	// ProviderIDTrakt is the Trakt provider id.
	ProviderIDTrakt = "trakt"
	// ProviderIDWatchmode is the Watchmode provider id.
	ProviderIDWatchmode = "watchmode"
	// ProviderIDSimkl is the Simkl provider id.
	ProviderIDSimkl = "simkl"
	// ProviderIDFanart is the Fanart.tv provider id.
	ProviderIDFanart = "fanart"
	// ProviderIDLLM is the LLM provider id.
	ProviderIDLLM = "llm"
)

// ProviderEnabledFunc reports whether an operator has a provider switched on.
//
// It is one function rather than a list of names so the enricher never learns *why* a
// provider is off (an operator switch, a missing credential, a removed adapter): it asks
// about the id it is about to call and is told yes or no. The wiring layer supplies it,
// backed by pkg/provider.Registry, which is the single owner of enablement.
type ProviderEnabledFunc func(providerID string) bool

// Enricher chains multiple metadata providers with validation.
type Enricher struct {
	tmdb      *TMDBClient
	omdb      *OMDBClient
	fanart    *FanartClient
	watchmode *WatchmodeClient
	trakt     *TraktClient
	simkl     *SimklClient
	llm       *llm.Client
	psm       *db.ProviderStateManager
	cfg       config.Scanner
	logger    *slog.Logger
	// enabled is the operator enablement gate. Nil means "no gate was supplied", in
	// which case every configured provider is consulted exactly as before the
	// registry existed. See SetProviderEnabled.
	enabled ProviderEnabledFunc

	// external holds providers supplied from outside this package, discovered through the
	// provider contract rather than named by the constants above. externalMu guards it: the
	// list is set at startup and read on every enrichment.
	external   []provider.Provider
	externalMu sync.RWMutex
}

// NewEnricher creates a new enricher with all providers.
func NewEnricher(
	tmdb *TMDBClient,
	omdb *OMDBClient,
	fanart *FanartClient,
	watchmode *WatchmodeClient,
	trakt *TraktClient,
	simkl *SimklClient,
	llm *llm.Client,
	psm *db.ProviderStateManager,
	cfg config.Scanner,
) *Enricher {
	return &Enricher{
		tmdb:      tmdb,
		omdb:      omdb,
		fanart:    fanart,
		watchmode: watchmode,
		trakt:     trakt,
		simkl:     simkl,
		llm:       llm,
		psm:       psm,
		cfg:       cfg,
		logger:    slog.Default(),
	}
}

// SetProviderEnabled installs the operator enablement gate and returns the enricher so
// the wiring reads in one statement.
//
// The gate is consulted immediately before each provider call: a provider the operator
// has switched off is not called, while every provider that is switched on keeps the
// existing position in the fallback ladder, so a default configuration enriches exactly
// as it did before. Passing nil removes the gate and restores that historical behaviour,
// which is what a focused unit test wants when it exercises one provider in isolation.
func (e *Enricher) SetProviderEnabled(enabled ProviderEnabledFunc) *Enricher {
	e.enabled = enabled
	return e
}

// SetExternalProviders installs providers supplied from outside this package.
//
// This exists because the stages below name their providers with constants: without it, a
// provider registered through the contract could be listed, probed and enabled while the
// pipeline still had no way to reach it. Discovery is what makes "external providers
// participate in enrichment" true rather than merely possible.
func (e *Enricher) SetExternalProviders(providers []provider.Provider) *Enricher {
	e.externalMu.Lock()
	defer e.externalMu.Unlock()
	e.external = providers
	return e
}

// externalProviders returns a snapshot so a merge cannot race a configuration change.
func (e *Enricher) externalProviders() []provider.Provider {
	e.externalMu.RLock()
	defer e.externalMu.RUnlock()
	return e.external
}

// mergeExternalProviders asks each enabled external provider for a record and fills only the
// fields that are still empty.
//
// Conservative by design: a provider supplied from outside the repository must not overwrite
// what the built-in ladder established, or an unvetted source could quietly rewrite a
// catalogue. Failures are logged and skipped - one misbehaving provider must not fail a scan.
func (e *Enricher) mergeExternalProviders(ctx context.Context, m *Movie) {
	for _, p := range e.externalProviders() {
		if p == nil {
			continue
		}
		id := p.Identity().ID
		if !e.mayUse(id) {
			continue
		}
		if health := p.Health(ctx); !health.Usable() {
			if e.logger != nil {
				e.logger.Debug("external provider not usable, skipping", "provider", id,
					"state", health.State, "reason", health.Reason)
			}
			continue
		}

		detailer, ok := p.(provider.Detailer)
		if !ok {
			continue
		}

		record, err := detailer.Details(ctx, provider.Ref{
			TMDBID: m.TMDBID,
			IMDbID: m.IMDBID,
			Title:  m.CanonicalTitle,
			Year:   m.Year,
		})
		if err != nil {
			if e.logger != nil {
				e.logger.Warn("external provider failed, skipping its contribution",
					"provider", id, "error", err)
			}
			continue
		}
		if record == nil {
			// A healthy no-match, not a failure: nothing to merge and nothing to record.
			continue
		}

		if m.Plot == "" && record.Overview != "" {
			m.Plot = record.Overview
		}
		if m.Rating == "" && record.Rating > 0 {
			m.Rating = strconv.FormatFloat(record.Rating, 'f', 1, 64)
		}
		if len(m.Genres) == 0 && len(record.Genres) > 0 {
			m.Genres = record.Genres
		}
		if m.Runtime == 0 && record.Runtime > 0 {
			m.Runtime = record.Runtime
		}
		if m.Year == 0 && record.Year > 0 {
			m.Year = record.Year
		}
		m.EnrichmentSources = appendUnique(m.EnrichmentSources, id)
	}
}

// appendUnique appends value unless it is already present, so a provider that contributes to
// several stages is not listed repeatedly.
func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// mayUse reports whether providerID may be called.
//
// A nil gate answers yes: no registry is wired, so nothing has told this enricher to stay
// away from a provider. A false answer is an operator decision, and calling the provider
// anyway would make `catalog providers disable <id>` and PATCH /api/v1/providers/{id} a
// decoration instead of a switch.
func (e *Enricher) mayUse(providerID string) bool {
	if e.enabled == nil {
		return true
	}
	if e.enabled(providerID) {
		return true
	}
	if e.logger != nil {
		// Debug, not Warn: the operator chose this, so it is not an incident. It is
		// still recorded because "why is this field empty" is otherwise unanswerable.
		e.logger.Debug("provider disabled by operator, skipping", "provider", providerID)
	}
	return false
}

// Enrich enriches movie metadata using all available providers.
//
// It runs the built-in ladder, then gives any externally supplied providers their turn. The two
// are separate on purpose: the built-ins are named by constant and have bespoke merge rules,
// while an external provider is discovered through the contract and merged conservatively.
func (e *Enricher) Enrich(ctx context.Context, parsed *parser.ParsedFilename, analysis *analyzer.VideoAnalysis) (*Movie, error) {
	movie, err := e.enrichBuiltIn(ctx, parsed, analysis)
	if err != nil || movie == nil {
		return nil, err
	}
	e.mergeExternalProviders(ctx, movie)
	return movie, nil
}

// enrichBuiltIn is the historical pipeline: deterministic parse, TMDB, OMDB, LLM, then the
// availability and artwork stages. It validates the result and retries with fallbacks until
// complete or all fail.
func (e *Enricher) enrichBuiltIn(ctx context.Context, parsed *parser.ParsedFilename, analysis *analyzer.VideoAnalysis) (*Movie, error) {
	var lastErr error
	var m *Movie

	// Stage 1: TMDB Search with clean title + year
	title := parsed.Title
	year := ""
	if parsed.Year > 0 {
		year = fmt.Sprintf("%d", parsed.Year)
	}

	// Check if TMDB provider is ready (not in cooldown or auth_failed)
	// The operator gate is checked before the provider-state check and before the call:
	// a provider the operator switched off must not be called even when it is healthy,
	// and must not have its cooldown bookkeeping churned for a call that never happens.
	tmdbReady, err := e.psm.IsProviderReady(ProviderIDTMDB)
	if err != nil {
		e.logger.Warn("TMDB provider state check failed", "error", err)
	} else if !tmdbReady {
		e.logger.Warn("TMDB provider not ready (cooldown or auth_failed), skipping")
	}

	if tmdbReady && e.mayUse(ProviderIDTMDB) {
		// Assign, do not declare: ':=' here shadowed the outer m/err, so a TMDB
		// result that later failed the strict gate was invisible to the OMDB
		// fallback and to fillMissingFields — TMDB data was silently discarded.
		m, err = e.enrichWithTMDB(ctx, title, year)
		if err != nil {
			lastErr = err
			if isNotFound(err) {
				// The provider answered correctly and simply has no match. Treat
				// it as a healthy response so an obscure title cannot cool the
				// provider down and blank enrichment for other films.
				if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDTMDB); perr != nil {
					e.logger.Warn("failed to record TMDB provider state", "error", perr)
				}
				e.logger.Warn("TMDB has no match", "title", title, "year", year)
			} else {
				if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDTMDB, extractErrorCode(err), err.Error()); perr != nil {
					e.logger.Warn("failed to record TMDB provider state", "error", perr)
				}
				e.logger.Warn("TMDB enrichment failed", "title", title, "year", year, "error", err)
			}
		} else if m != nil {
			// Record success
			if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDTMDB); perr != nil {
				e.logger.Warn("failed to record TMDB provider success", "error", perr)
			}
			// Accept the result; the strict field set only decides complete vs partial.
			if e.finaliseAcceptance(m) {
				// Enrich with Watchmode streaming availability
				watchReady, werr := e.psm.IsProviderReady(ProviderIDWatchmode)
				if werr != nil {
					e.logger.Warn("Watchmode provider state check failed", "error", werr)
				} else if watchReady && e.mayUse(ProviderIDWatchmode) && e.watchmode != nil && m.TMDBID > 0 {
					if wmResp, err := e.watchmode.SearchByTMDBID(ctx, m.TMDBID); err == nil && wmResp != nil {
						wmMovie := wmResp.ToMovie()
						if len(wmMovie.WatchProviders) > 0 {
							m.WatchProviders = wmMovie.WatchProviders
						}
						if m.ReleaseDate == "" && wmMovie.ReleaseDate != "" {
							m.ReleaseDate = wmMovie.ReleaseDate
						}
						if m.Runtime == 0 && wmMovie.Runtime > 0 {
							m.Runtime = wmMovie.Runtime
						}
						if m.Rating == "" && wmMovie.Rating != "" {
							m.Rating = wmMovie.Rating
						}
						m.EnrichmentSources = append(m.EnrichmentSources, ProviderIDWatchmode)
					} else if err != nil {
						// Record Watchmode failure
						if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDWatchmode, extractErrorCode(err), err.Error()); perr != nil {
							e.logger.Warn("failed to record Watchmode provider state", "error", perr)
						}
					}
				}
				// Enrich with Trakt.tv metadata
				traktReady, terr := e.psm.IsProviderReady(ProviderIDTrakt)
				if terr != nil {
					e.logger.Warn("Trakt provider state check failed", "error", terr)
				} else if traktReady && e.mayUse(ProviderIDTrakt) && e.trakt != nil && m.TMDBID > 0 {
					if tm, err := e.trakt.GetMovie(ctx, m.TMDBID); err == nil && tm != nil {
						tmMovie := tm.ToMovie()
						// Merge Trakt fields
						if tmMovie.Rating != "" {
							m.Rating = tmMovie.Rating
						}
						if tmMovie.Plot != "" && len(tmMovie.Plot) > len(m.Plot) {
							m.Plot = tmMovie.Plot
						}
						if len(tmMovie.Genres) > 0 && len(m.Genres) == 0 {
							m.Genres = tmMovie.Genres
						}
						if len(tmMovie.Cast) > 0 && len(m.Cast) == 0 {
							m.Cast = tmMovie.Cast
						}
						m.EnrichmentSources = append(m.EnrichmentSources, ProviderIDTrakt)
					} else if err != nil {
						if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDTrakt, extractErrorCode(err), err.Error()); perr != nil {
							e.logger.Warn("failed to record Trakt provider state", "error", perr)
						}
					}
				}
				// Enrich with Simkl metadata
				simklReady, serr := e.psm.IsProviderReady(ProviderIDSimkl)
				if serr != nil {
					e.logger.Warn("Simkl provider state check failed", "error", serr)
				} else if simklReady && e.mayUse(ProviderIDSimkl) && e.simkl != nil && m.TMDBID > 0 {
					if sm, err := e.simkl.SearchMovie(ctx, m.TMDBID); err == nil && sm != nil {
						smMovie := sm.ToMovie()
						// Merge Simkl fields
						if smMovie.Rating != "" {
							m.Rating = smMovie.Rating
						}
						if smMovie.Plot != "" && len(smMovie.Plot) > len(m.Plot) {
							m.Plot = smMovie.Plot
						}
						if len(smMovie.Genres) > 0 && len(m.Genres) == 0 {
							m.Genres = smMovie.Genres
						}
						if len(smMovie.Cast) > 0 && len(m.Cast) == 0 {
							m.Cast = smMovie.Cast
						}
						m.EnrichmentSources = append(m.EnrichmentSources, ProviderIDSimkl)
					} else if err != nil {
						if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDSimkl, extractErrorCode(err), err.Error()); perr != nil {
							e.logger.Warn("failed to record Simkl provider state", "error", perr)
						}
					}
				}
				e.enrichArtwork(ctx, m)
				return m, nil
			}
			e.logger.Warn("TMDB result failed validation", "title", title)
			lastErr = fmt.Errorf("tmdb validation failed for %q", title)
		}
	}

	// Stage 2: OMDB fallback (by IMDB ID if available, or title+year)
	omdbReady, oerr := e.psm.IsProviderReady(ProviderIDOMDB)
	if oerr != nil {
		e.logger.Warn("OMDB provider state check failed", "error", oerr)
	} else if omdbReady && e.mayUse(ProviderIDOMDB) && e.omdb != nil && len(e.omdb.apiKeys) > 0 {
		m, err = e.enrichWithOMDB(ctx, m, title, year)
		if err != nil {
			lastErr = err
			if isNotFound(err) {
				// OMDB answered correctly with no match: healthy, not a failure.
				if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDOMDB); perr != nil {
					e.logger.Warn("failed to record OMDB provider state", "error", perr)
				}
				e.logger.Warn("OMDB has no match", "title", title, "year", year)
			} else {
				if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDOMDB, extractErrorCode(err), err.Error()); perr != nil {
					e.logger.Warn("failed to record OMDB provider state", "error", perr)
				}
				e.logger.Warn("OMDB enrichment failed", "error", err)
			}
		} else if m != nil {
			if e.finaliseAcceptance(m) {
				if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDOMDB); perr != nil {
					e.logger.Warn("failed to record OMDB provider success", "error", perr)
				}
				e.enrichArtwork(ctx, m)
				return m, nil
			}
			e.logger.Warn("OMDB result failed validation", "title", title)
			lastErr = fmt.Errorf("omdb validation failed for %q", title)
		}
	}

	// Stage 3: LLM Disambiguation (only for ambiguous content)
	// Stage 3 needs two providers to produce a result: the LLM names a title and TMDB
	// resolves it (enrichWithLLM calls enrichWithTMDB). The stage is therefore skipped
	// when an operator has switched either one off, rather than calling a provider they
	// disabled from inside a stage named after a different one.
	llmReady, lerr := e.psm.IsProviderReady(ProviderIDLLM)
	if lerr != nil {
		e.logger.Warn("LLM provider state check failed", "error", lerr)
	} else if llmReady && e.mayUse(ProviderIDLLM) && e.mayUse(ProviderIDTMDB) && e.llm != nil && parsed.Confidence < e.cfg.MetadataConfidenceThreshold {
		m, err = e.enrichWithLLM(ctx, parsed, analysis)
		if err != nil {
			lastErr = err
			if isNotFound(err) {
				// The LLM answered; the follow-up TMDB lookup simply has no record
				// of the title it named. Charging that to the LLM cooled down a
				// working provider and then skipped it for unrelated files.
				if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDLLM); perr != nil {
					e.logger.Warn("failed to record LLM provider state", "error", perr)
				}
				e.logger.Warn("LLM identified a title TMDB has no record of",
					"title", title, "year", year)
			} else {
				if perr := e.psm.UpdateProviderStateAfterFailure(ProviderIDLLM, extractErrorCode(err), err.Error()); perr != nil {
					e.logger.Warn("failed to record LLM provider state", "error", perr)
				}
				e.logger.Warn("LLM enrichment failed", "error", err)
			}
		} else if m != nil {
			if e.finaliseAcceptance(m) {
				if perr := e.psm.UpdateProviderStateAfterSuccess(ProviderIDLLM); perr != nil {
					e.logger.Warn("failed to record LLM provider success", "error", perr)
				}
				e.enrichArtwork(ctx, m)
				return m, nil
			}
			e.logger.Warn("LLM result failed validation", "title", title)
		}
	}

	// If we got a movie but it's incomplete, try to fill gaps
	if m != nil {
		m = e.fillMissingFields(ctx, m)
		if e.finaliseAcceptance(m) {
			return m, nil
		}
	}

	return nil, fmt.Errorf("all enrichment failed for %q (%q): %w", title, year, lastErr)
}

// errNotFound marks "the provider answered correctly but has no match".
//
// This is a normal outcome for obscure titles and must NOT be recorded as a
// provider failure: doing so burned through consecutive_failures, tripped the
// health cooldown, and then silently skipped the provider for unrelated titles
// for the rest of the scan.
var errNotFound = errors.New("not found")

// isNotFound reports whether err represents a legitimate "no match" answer.
func isNotFound(err error) bool {
	return errors.Is(err, errNotFound)
}

func (e *Enricher) enrichWithTMDB(ctx context.Context, title, year string) (*Movie, error) {
	// Search
	searchResp, err := e.tmdb.SearchMovie(ctx, title, year)
	if err != nil {
		return nil, err
	}
	if searchResp == nil || len(searchResp.Results) == 0 {
		return nil, fmt.Errorf("%w: no TMDB results", errNotFound)
	}

	// Disambiguate if multiple results
	tmdbID := e.disambiguateTMDBResults(searchResp.Results, title, year)
	if tmdbID == 0 {
		return nil, fmt.Errorf("%w: could not disambiguate TMDB results", errNotFound)
	}

	// Get full details
	details, err := e.tmdb.GetMovieDetails(ctx, tmdbID)
	if err != nil {
		return nil, err
	}

	m := e.tmdbDetailsToMovie(details)

	// Get alternative titles
	if alt, err := e.tmdb.GetAlternativeTitles(ctx, tmdbID); err == nil && alt != nil {
		for _, t := range alt.Titles {
			if t.Title != "" && t.Title != m.CanonicalTitle {
				m.AlternativeTitles = append(m.AlternativeTitles, t.Title)
			}
		}
	}

	// Get credits
	if credits, err := e.tmdb.GetCredits(ctx, tmdbID); err == nil && credits != nil {
		for _, c := range credits.Cast {
			if c.Order < 15 {
				m.Cast = append(m.Cast, CastMember{
					Name:        c.Name,
					Character:   c.Character,
					Order:       c.Order,
					ProfilePath: c.ProfilePath,
				})
			}
		}
		for _, c := range credits.Crew {
			if c.Department == "Directing" || c.Department == "Writing" || c.Department == "Production" {
				m.Crew = append(m.Crew, CrewMember{
					Name:        c.Name,
					Department:  c.Department,
					Job:         c.Job,
					ProfilePath: c.ProfilePath,
				})
			}
		}

		// Build actors string for backward compat
		var actors []string
		for _, c := range m.Cast {
			if c.Character != "" {
				actors = append(actors, fmt.Sprintf("%s as %s", c.Name, c.Character))
			} else {
				actors = append(actors, c.Name)
			}
		}
		m.Actors = strings.Join(actors, ", ")
	}

	// Get best poster/backdrop URLs
	if posterURL, err := e.tmdb.GetBestPosterURL(ctx, tmdbID); err == nil {
		m.PosterPath = posterURL
	}
	if backdropURL, err := e.tmdb.GetBestBackdropURL(ctx, tmdbID); err == nil {
		m.BackdropPath = backdropURL
	}

	m.EnrichmentSources = append(m.EnrichmentSources, ProviderIDTMDB)
	m.EnrichmentVersion = 1
	m.LastEnrichedAt = time.Now().UTC().Format(time.RFC3339)

	return m, nil
}

func (e *Enricher) disambiguateTMDBResults(results []TMDBMovie, title, year string) int {
	if len(results) == 1 {
		return results[0].ID
	}

	// Score each result
	type scored struct {
		id    int
		score float64
	}

	var scoredResults []scored
	for _, r := range results {
		score := 0.0

		// Title similarity
		if strings.EqualFold(r.Title, title) {
			score += 100
		} else if strings.Contains(strings.ToLower(r.Title), strings.ToLower(title)) {
			score += 50
		}

		// Year match
		if year != "" && r.ReleaseDate != "" {
			if strings.HasPrefix(r.ReleaseDate, year) {
				score += 30
			}
		}

		// Popularity
		score += r.Popularity * 0.1
		score += r.VoteAverage * 2

		scoredResults = append(scoredResults, scored{id: r.ID, score: score})
	}

	// Return highest scored
	best := scoredResults[0]
	for _, s := range scoredResults[1:] {
		if s.score > best.score {
			best = s
		}
	}

	return best.id
}

func (e *Enricher) tmdbDetailsToMovie(d *TMDBDetails) *Movie {
	m := &Movie{
		TMDBID:           d.ID,
		IMDBID:           d.IMDBID,
		CanonicalTitle:   d.Title,
		OriginalTitle:    d.OriginalTitle,
		Plot:             d.Overview,
		Tagline:          d.Tagline,
		Language:         d.OriginalLanguage,
		ReleaseDate:      d.ReleaseDate,
		Runtime:          d.Runtime,
		ScoreTMDb:        d.VoteAverage,
		PosterPath:       d.PosterPath,
		BackdropPath:     d.BackdropPath,
		EnrichmentStatus: "partial",
	}

	// Guard the slice: a 1-3 character release_date used to panic here, and the
	// panic happened in a scan worker goroutine with no recover, killing the run.
	if len(d.ReleaseDate) >= 4 {
		if y, err := strconv.Atoi(d.ReleaseDate[:4]); err == nil {
			m.Year = y
		}
	}

	for _, g := range d.Genres {
		m.Genres = append(m.Genres, g.Name)
	}

	if len(d.ProductionCountries) > 0 {
		for _, pc := range d.ProductionCountries {
			m.OriginCountry = append(m.OriginCountry, pc.ISO3166_1)
		}
	}

	// Process release dates for certifications
	if d.ReleaseDates.Results != nil {
		for _, rd := range d.ReleaseDates.Results {
			for _, r := range rd.ReleaseDates {
				if r.Certification != "" {
					if m.Certifications == nil {
						m.Certifications = make(map[string]string)
					}
					m.Certifications[rd.ISO3166_1] = r.Certification
				}
				if r.ReleaseDate != "" && m.ReleaseDate == "" {
					m.ReleaseDate = r.ReleaseDate
				}
			}
		}
	}

	// Process watch providers
	if d.WatchProviders.Results != nil {
		m.WatchProviders = make(map[string][]string)
		for country, wp := range d.WatchProviders.Results {
			var providers []string
			for _, p := range wp.Flatrate {
				providers = append(providers, p.ProviderName)
			}
			for _, p := range wp.Rent {
				providers = append(providers, p.ProviderName+" (rent)")
			}
			for _, p := range wp.Buy {
				providers = append(providers, p.ProviderName+" (buy)")
			}
			if len(providers) > 0 {
				m.WatchProviders[country] = providers
			}
		}
	}

	return m
}

func (e *Enricher) enrichWithOMDB(ctx context.Context, existing *Movie, title, year string) (*Movie, error) {
	var omdbResp *OMDBResponse
	var err error

	// Try by IMDB ID first if we have it
	if existing != nil && existing.IMDBID != "" {
		omdbResp, err = e.omdb.SearchByIMDBID(ctx, existing.IMDBID)
	} else {
		omdbResp, err = e.omdb.SearchByTitle(ctx, title, year)
	}

	if err != nil {
		return nil, err
	}
	if omdbResp == nil {
		return nil, fmt.Errorf("no OMDB result")
	}

	m := omdbResp.ToMovie()

	// Merge with existing if we have one
	if existing != nil {
		m = e.mergeMovies(existing, m)
	}

	m.EnrichmentSources = append(m.EnrichmentSources, ProviderIDOMDB)

	return m, nil
}

func (e *Enricher) enrichWithLLM(ctx context.Context, parsed *parser.ParsedFilename, analysis *analyzer.VideoAnalysis) (*Movie, error) {
	if e.llm == nil {
		return nil, fmt.Errorf("LLM client not configured")
	}

	// Build prompt with all available info
	prompt := e.buildLLMPrompt(parsed, analysis)

	ident, err := e.llm.IdentifyMovie(prompt)
	if err != nil {
		return nil, err
	}

	// Now enrich with TMDB using LLM result
	return e.enrichWithTMDB(ctx, ident.Title, fmt.Sprintf("%d", ident.Year))
}

func (e *Enricher) buildLLMPrompt(parsed *parser.ParsedFilename, analysis *analyzer.VideoAnalysis) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("Identify the movie from this filename: %s", parsed.RawParts))
	parts = append(parts, fmt.Sprintf("Parsed title: %s", parsed.Title))
	if parsed.Year > 0 {
		parts = append(parts, fmt.Sprintf("Year: %d", parsed.Year))
	}
	parts = append(parts, fmt.Sprintf("Quality hint: %s", parsed.QualityHint))
	parts = append(parts, fmt.Sprintf("Source hint: %s", parsed.SourceHint))
	parts = append(parts, fmt.Sprintf("Codec hint: %s", parsed.CodecHint))

	if analysis != nil && analysis.VideoStream != nil {
		parts = append(parts, fmt.Sprintf("Video: %s %dx%d %s", analysis.VideoStream.CodecName, analysis.VideoStream.Width, analysis.VideoStream.Height, analysis.VideoStream.HDRType))
		if len(analysis.AudioStreams) > 0 {
			parts = append(parts, fmt.Sprintf("Audio: %s %dch", analysis.AudioStreams[0].CodecName, analysis.AudioStreams[0].Channels))
		}
	}

	parts = append(parts, "Return JSON: {title, year, confidence}")

	return strings.Join(parts, "\n")
}

func (e *Enricher) enrichArtwork(ctx context.Context, m *Movie) {
	if !e.mayUse(ProviderIDFanart) {
		return
	}
	if e.fanart == nil || e.fanart.cfg.APIKey == "" {
		return
	}
	if m.TMDBID == 0 {
		return
	}

	// Get logos, clearart, discart
	if logoURL, err := e.fanart.GetBestLogo(ctx, m.TMDBID); err == nil && logoURL != "" {
		m.LogoPath = logoURL
	}
	if clearartURL, err := e.fanart.GetBestClearart(ctx, m.TMDBID); err == nil && clearartURL != "" {
		m.ClearartPath = clearartURL
	}
	if discartURL, err := e.fanart.GetBestDiscart(ctx, m.TMDBID); err == nil && discartURL != "" {
		m.DiscartPath = discartURL
	}
}

// acceptMovie reports whether an enrichment result is good enough to catalogue.
//
// This is deliberately weaker than validateMovie. validateMovie demands the full
// TMDB field set (a TMDB id, an original-size TMDB poster, cast, genres, runtime),
// which no other provider can supply — so using it as the acceptance gate made
// every fallback rung unreachable: an OMDB-only result always "failed validation"
// and was thrown away, which is the opposite of what a fallback chain is for.
//
// A result is acceptable when it is anchored by at least one external identifier
// and carries a real title, a plausible year and a plot. Richer providers still
// produce richer rows; poorer ones produce an honestly-labelled partial row.
func (e *Enricher) acceptMovie(m *Movie) bool {
	if m == nil {
		return false
	}
	if m.CanonicalTitle == "" || len(m.CanonicalTitle) < 2 {
		return false
	}
	if m.Year < 1888 || m.Year > time.Now().Year()+2 {
		return false
	}
	anchored := m.TMDBID > 0 || (strings.HasPrefix(m.IMDBID, "tt") && len(m.IMDBID) >= 7)
	if !anchored {
		return false
	}
	if m.Plot == "" || len(m.Plot) < 10 {
		return false
	}
	return true
}

// finaliseAcceptance applies the enrichment status to an accepted result and
// reports whether it is catalogue-worthy. A result that meets the strict field
// set is "complete"; anything else is "partial", never silently "complete".
func (e *Enricher) finaliseAcceptance(m *Movie) bool {
	if !e.acceptMovie(m) {
		return false
	}
	if e.validateMovie(m) {
		return true // validateMovie already set EnrichmentStatus = "complete"
	}
	if m.EnrichmentStatus == "" {
		m.EnrichmentStatus = "partial"
	}
	return true
}

func (e *Enricher) validateMovie(m *Movie) bool {
	if m == nil {
		return false
	}
	if m.CanonicalTitle == "" || len(m.CanonicalTitle) < 2 {
		return false
	}
	if m.Year < 1888 || m.Year > time.Now().Year()+2 {
		return false
	}
	if m.TMDBID <= 0 {
		return false
	}
	if m.IMDBID == "" || !strings.HasPrefix(m.IMDBID, "tt") || len(m.IMDBID) < 7 {
		return false
	}
	if m.Plot == "" || len(m.Plot) < 10 {
		return false
	}
	if m.Language == "" || len(m.Language) != 2 {
		return false
	}
	if m.Actors == "" && len(m.Cast) == 0 {
		return false
	}
	if m.PosterPath == "" || !strings.Contains(m.PosterPath, "image.tmdb.org/t/p/original") {
		return false
	}
	if len(m.Genres) == 0 {
		return false
	}
	if len(m.Cast) == 0 {
		return false
	}
	if m.Runtime <= 0 {
		return false
	}

	m.EnrichmentStatus = "complete"
	return true
}

func (e *Enricher) fillMissingFields(ctx context.Context, m *Movie) *Movie {
	// If we have TMDB ID but missing some fields, try to fetch them. This second TMDB
	// round trip is a provider call like any other, so it passes the same gate as the
	// first one instead of slipping past an operator's disable.
	if m.TMDBID > 0 && e.mayUse(ProviderIDTMDB) {
		if details, err := e.tmdb.GetMovieDetails(ctx, m.TMDBID); err == nil {
			// Fill in missing fields from details
			if m.Plot == "" {
				m.Plot = details.Overview
			}
			if m.Runtime == 0 {
				m.Runtime = details.Runtime
			}
			if len(m.Genres) == 0 {
				for _, g := range details.Genres {
					m.Genres = append(m.Genres, g.Name)
				}
			}
			if len(m.Cast) == 0 {
				if credits, err := e.tmdb.GetCredits(ctx, m.TMDBID); err == nil && credits != nil {
					for _, c := range credits.Cast {
						if c.Order < 15 {
							m.Cast = append(m.Cast, CastMember{
								Name:        c.Name,
								Character:   c.Character,
								Order:       c.Order,
								ProfilePath: c.ProfilePath,
							})
						}
					}
				}
			}
			if m.Actors == "" && len(m.Cast) > 0 {
				var actors []string
				for _, c := range m.Cast {
					if c.Character != "" {
						actors = append(actors, fmt.Sprintf("%s as %s", c.Name, c.Character))
					} else {
						actors = append(actors, c.Name)
					}
				}
				m.Actors = strings.Join(actors, ", ")
			}
		}
	}
	return m
}

func (e *Enricher) mergeMovies(base, overlay *Movie) *Movie {
	// Non-empty overlay fields override base
	if overlay.CanonicalTitle != "" {
		base.CanonicalTitle = overlay.CanonicalTitle
	}
	if overlay.Year > 0 {
		base.Year = overlay.Year
	}
	if overlay.IMDBID != "" {
		base.IMDBID = overlay.IMDBID
	}
	if overlay.Plot != "" && len(overlay.Plot) > len(base.Plot) {
		base.Plot = overlay.Plot
	}
	if overlay.Actors != "" {
		base.Actors = overlay.Actors
	}
	if overlay.ScoreIMDB > 0 {
		base.ScoreIMDB = overlay.ScoreIMDB
	}
	if overlay.ScoreRottenTomatoes > 0 {
		base.ScoreRottenTomatoes = overlay.ScoreRottenTomatoes
	}
	if overlay.ScoreMetacritic > 0 {
		base.ScoreMetacritic = overlay.ScoreMetacritic
	}
	if overlay.PosterPath != "" {
		base.PosterPath = overlay.PosterPath
	}
	if overlay.BackdropPath != "" {
		base.BackdropPath = overlay.BackdropPath
	}
	if len(overlay.Genres) > 0 {
		base.Genres = overlay.Genres
	}
	if len(overlay.Cast) > 0 {
		base.Cast = overlay.Cast
	}
	if overlay.Runtime > 0 {
		base.Runtime = overlay.Runtime
	}
	if overlay.Certifications != nil {
		base.Certifications = overlay.Certifications
	}
	if overlay.ReleaseDates != nil {
		base.ReleaseDates = overlay.ReleaseDates
	}
	if overlay.WatchProviders != nil {
		base.WatchProviders = overlay.WatchProviders
	}
	base.EnrichmentSources = append(base.EnrichmentSources, overlay.EnrichmentSources...)
	return base
}

// extractErrorCode extracts an HTTP status code from an error message.
// Provider errors may contain status codes in various formats.
func extractErrorCode(err error) int {
	if err == nil {
		return 0
	}
	errStr := err.Error()
	// Try to extract a 3-digit HTTP status code from the error message
	for i := 0; i <= len(errStr)-3; i++ {
		if errStr[i] >= '0' && errStr[i] <= '9' &&
			errStr[i+1] >= '0' && errStr[i+1] <= '9' &&
			errStr[i+2] >= '0' && errStr[i+2] <= '9' {
			code := 0
			fmt.Sscanf(errStr[i:i+3], "%d", &code)
			if code >= 100 && code <= 599 {
				return code
			}
		}
	}
	return 0
}
