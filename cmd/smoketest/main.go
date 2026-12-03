// Command smoketest exercises every SDK method against a running catalogue service.
//
// Why this exists: unit tests with httptest prove the SDK parses what the tests feed it.
// They cannot prove the SDK and the real server agree about paths, query parameters,
// status codes or JSON field names. This runner talks to a live instance and reports
// PASS/FAIL per call, so "the SDK works" is something that can be shown rather than
// asserted.
//
// Usage:
//
//	smoketest -base http://127.0.0.1:18099 [-movie 1] [-provider tmdb]
//
// Exit status is 0 only when every check passes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"llm-catalog/pkg/sdk"
)

func main() {
	base := flag.String("base", "http://127.0.0.1:8080", "base URL of the running API")
	movieID := flag.Int64("movie", 0, "a movie id to exercise (0 = take the first from the listing)")
	providerID := flag.String("provider", "tmdb", "a provider id to exercise")
	timeout := flag.Duration("timeout", 60*time.Second, "overall timeout")
	flag.Parse()

	client, err := sdk.New(*base, sdk.WithUserAgent("catalog-smoketest/1"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	runner := &runner{}
	runner.run(ctx, client, *movieID, *providerID)
	runner.report()
}

type runner struct {
	passed int
	failed int
}

func (r *runner) check(name string, fn func() error) {
	if err := fn(); err != nil {
		r.failed++
		fmt.Printf("FAIL  %-34s %v\n", name, err)
		return
	}
	r.passed++
	fmt.Printf("PASS  %-34s\n", name)
}

func (r *runner) report() {
	total := r.passed + r.failed
	fmt.Printf("\n%d/%d checks passed\n", r.passed, total)
	if r.failed > 0 {
		os.Exit(1)
	}
}

func (r *runner) run(ctx context.Context, c *sdk.Client, movieID int64, providerID string) {
	// Health
	r.check("Health", func() error {
		h, err := c.Health(ctx)
		if err != nil {
			return err
		}
		if h.Status == "" {
			return errors.New("empty status")
		}
		return nil
	})

	// Stats
	r.check("Movies.Stats", func() error {
		stats, err := c.Movies().Stats(ctx)
		if err != nil {
			return err
		}
		if stats.MovieCount < 0 {
			return fmt.Errorf("negative movie count %d", stats.MovieCount)
		}
		return nil
	})

	// List, and pick a movie id for the detail checks.
	var picked int64
	r.check("Movies.List", func() error {
		list, err := c.Movies().List(ctx, sdk.ListOptions{Limit: 5})
		if err != nil {
			return err
		}
		if len(list.Movies) == 0 {
			return errors.New("catalogue returned no movies")
		}
		if picked == 0 {
			picked = list.Movies[0].ID
		}
		return nil
	})

	if movieID > 0 {
		picked = movieID
	}

	r.check("Movies.Get", func() error {
		if picked == 0 {
			return errors.New("no movie id available to fetch")
		}
		movie, err := c.Movies().Get(ctx, picked)
		if err != nil {
			return err
		}
		if movie.ID != picked {
			return fmt.Errorf("asked for %d, got %d", picked, movie.ID)
		}
		return nil
	})

	r.check("Movies.Versions", func() error {
		versions, err := c.Movies().Versions(ctx, picked)
		if err != nil {
			return err
		}
		if len(versions.Versions) == 0 {
			return errors.New("expected at least one version")
		}
		return nil
	})

	var versionID int64
	r.check("Versions.Get", func() error {
		list, err := c.Movies().Versions(ctx, picked)
		if err != nil {
			return err
		}
		if len(list.Versions) == 0 {
			return errors.New("no versions to fetch")
		}
		versionID = list.Versions[0].ID
		v, err := c.Versions().Get(ctx, versionID)
		if err != nil {
			return err
		}
		if v.ID != versionID {
			return fmt.Errorf("asked for %d, got %d", versionID, v.ID)
		}
		return nil
	})

	r.check("Versions.Streams", func() error {
		if versionID == 0 {
			return errors.New("no version id available")
		}
		if _, err := c.Versions().Streams(ctx, versionID); err != nil {
			return err
		}
		return nil
	})

	r.check("Movies.Search", func() error {
		res, err := c.Movies().Search(ctx, "the", 3)
		if err != nil {
			return err
		}
		if res.Query != "the" {
			return fmt.Errorf("query echoed as %q", res.Query)
		}
		return nil
	})

	// A 404 must be typed, not a generic error: this is the contract clients branch on.
	r.check("Movies.Get 404 is typed", func() error {
		_, err := c.Movies().Get(ctx, 99999999)
		if err == nil {
			return errors.New("expected an error for an unknown id")
		}
		if !sdk.IsNotFound(err) {
			return fmt.Errorf("expected a 404 APIError, got %v", err)
		}
		return nil
	})

	// Providers: SC-001 expects the registry to be populated.
	r.check("Providers.List", func() error {
		list, err := c.Providers().List(ctx)
		if err != nil {
			return err
		}
		if len(list.Providers) == 0 {
			return errors.New("registry is empty - providers are not registered")
		}
		return nil
	})

	r.check("Providers.Get", func() error {
		p, err := c.Providers().Get(ctx, providerID)
		if err != nil {
			return err
		}
		if p.ID != providerID {
			return fmt.Errorf("asked for %q, got %q", providerID, p.ID)
		}
		return nil
	})

	// A no-op update proves the PATCH path without changing configuration.
	r.check("Providers.Update (round-trip)", func() error {
		current, err := c.Providers().Get(ctx, providerID)
		if err != nil {
			return err
		}
		enabled := current.Enabled
		updated, err := c.Providers().Update(ctx, providerID, sdk.ProviderUpdate{Enabled: &enabled})
		if err != nil {
			return err
		}
		if updated.ID != providerID {
			return fmt.Errorf("update returned provider %q", updated.ID)
		}
		return nil
	})

	r.check("Providers.Get unknown is 404", func() error {
		_, err := c.Providers().Get(ctx, "does-not-exist")
		if err == nil {
			return errors.New("expected an error for an unknown provider")
		}
		if !sdk.IsNotFound(err) {
			return fmt.Errorf("expected a 404 APIError, got %v", err)
		}
		return nil
	})

	// Assets: URL construction plus a real download for the picked movie.
	r.check("Assets.CoverURL", func() error {
		if picked == 0 {
			return errors.New("no movie id available")
		}
		if got := c.Assets().CoverURL(picked); got == "" {
			return errors.New("empty cover URL")
		}
		return nil
	})

	// /covers serves a VERSION's local cover_path, not the movie's remote poster_path, so
	// the probe has to look at versions. Not every version has a cover - /covers answers 404
	// for those - so find one that does rather than asserting on the first movie listed.
	r.check("Assets.Fetch cover", func() error {
		list, err := c.Movies().List(ctx, sdk.ListOptions{Limit: 40})
		if err != nil {
			return err
		}
		var tried int
		var lastErr error
		for _, m := range list.Movies {
			versions, err := c.Movies().Versions(ctx, m.ID)
			if err != nil {
				lastErr = err
				continue
			}
			for _, v := range versions.Versions {
				if v.CoverPath == "" {
					continue
				}
				tried++
				body, contentType, err := c.Assets().Fetch(ctx, c.Assets().CoverURL(m.ID))
				if err != nil {
					lastErr = err
					continue
				}
				if len(body) == 0 {
					lastErr = errors.New("empty image body")
					continue
				}
				if contentType == "" {
					lastErr = errors.New("no content type")
					continue
				}
				fmt.Printf("      cover for movie %d: %d bytes, %s\n", m.ID, len(body), contentType)
				return nil
			}
		}
		if tried == 0 {
			return errors.New("no version with a local cover in the first 40 movies; cannot verify the cover route")
		}
		return fmt.Errorf("tried %d movies with local covers, all failed: %w", tried, lastErr)
	})
}
