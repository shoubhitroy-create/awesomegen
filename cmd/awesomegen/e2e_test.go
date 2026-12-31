package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	httpgh "github.com/davidcollom/awesomegen/internal/github"
	"github.com/davidcollom/awesomegen/internal/scrape"
)

// hostRewriteTransport redirects requests for api.github.com to a local
// httptest server and rejects any other host so the test can never make an
// external network call.
type hostRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt hostRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.EqualFold(req.URL.Host, "api.github.com") {
		return nil, fmt.Errorf("unexpected external request to %s", req.URL)
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	clone.RequestURI = ""
	return rt.base.RoundTrip(clone)
}

// newOfflineGenerator wires a real HTMLScraper and a real GitHub RESTClient
// to local httptest servers without touching production code or making any
// external network requests.
//
// Because httpgh.New captures http.DefaultTransport at construction time,
// callers must not run in parallel with other tests that rely on it.
func newOfflineGenerator(t *testing.T, scrapeHandler, ghHandler http.HandlerFunc) (*generator, *atomic.Int32, *atomic.Int32) {
	t.Helper()

	var scrapeHits, ghHits atomic.Int32

	scrapeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scrapeHits.Add(1)
		scrapeHandler(w, r)
	}))
	t.Cleanup(scrapeSrv.Close)

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghHits.Add(1)
		ghHandler(w, r)
	}))
	t.Cleanup(ghSrv.Close)

	ghURL, err := url.Parse(ghSrv.URL)
	require.NoError(t, err)

	origTransport := http.DefaultTransport
	http.DefaultTransport = hostRewriteTransport{
		target: ghURL,
		base:   ghSrv.Client().Transport,
	}
	ghClient := httpgh.New("")
	http.DefaultTransport = origTransport

	sc := scrape.NewScraper(logr.Discard())
	sc.BaseURL = scrapeSrv.URL

	now := time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)
	return &generator{
		Scraper: sc,
		GH:      ghClient,
		Clock:   clockwork.NewFakeClockAt(now),
		Log:     logr.Discard(),
	}, &scrapeHits, &ghHits
}

func starsListFixtureHandler(t *testing.T) http.HandlerFunc {
	t.Helper()
	html, err := os.ReadFile(filepath.Join("..", "..", "testdata", "stars_list_page.html"))
	require.NoError(t, err)

	return func(w http.ResponseWriter, r *http.Request) {
		// The fixture links to page 2; returning 404 for subsequent pages
		// mirrors GitHub and tells the scraper that the list has ended.
		if p := r.URL.Query().Get("page"); p != "" && p != "1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path != "/stars/davidcollom/lists/tools" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(html)
	}
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func TestCLIEndToEndPipeline(t *testing.T) {
	pushed := time.Date(2026, time.October, 28, 14, 58, 59, 0, time.UTC)
	repos := map[string]map[string]any{
		"/repos/davidcollom/awesomegen": {
			"full_name":        "davidcollom/awesomegen",
			"html_url":         "https://github.com/davidcollom/awesomegen",
			"description":      "Generates Awesome list README files from GitHub Star Lists.",
			"stargazers_count": 420,
			"license":          map[string]any{"spdx_id": "MIT"},
			"topics":           []string{"awesome-list", "go"},
			"archived":         false,
			"pushed_at":        pushed.Format(time.RFC3339),
		},
		"/repos/cli/cli": {
			"full_name":        "cli/cli",
			"html_url":         "https://github.com/cli/cli",
			"description":      "GitHub's official command line tool",
			"stargazers_count": 30000,
			"license":          map[string]any{"spdx_id": "MIT"},
			"topics":           []string{"cli", "git"},
			"archived":         false,
			"pushed_at":        pushed.Format(time.RFC3339),
		},
		"/repos/golang/go": {
			"full_name":        "golang/go",
			"html_url":         "https://github.com/golang/go",
			"description":      "The Go programming language",
			"stargazers_count": 120000,
			"license":          map[string]any{"spdx_id": "BSD-3-Clause"},
			"topics":           []string{"go", "compiler"},
			"archived":         false,
			"pushed_at":        pushed.Format(time.RFC3339),
		},
		"/repos/education/autograding-command-grader": {
			"full_name":        "education/autograding-command-grader",
			"html_url":         "https://github.com/education/autograding-command-grader",
			"description":      "Archived fixture repository",
			"stargazers_count": 50,
			"license":          map[string]any{"spdx_id": "MIT"},
			"topics":           []string{"education"},
			"archived":         true,
			"pushed_at":        pushed.Format(time.RFC3339),
		},
		"/repos/BurntSushi/ripgrep": {
			"full_name":        "BurntSushi/ripgrep",
			"html_url":         "https://github.com/BurntSushi/ripgrep",
			"description":      "Filtered out by min_stars",
			"stargazers_count": 5,
			"license":          map[string]any{"spdx_id": "NOASSERTION"},
			"topics":           []string{"search"},
			"archived":         false,
			"pushed_at":        pushed.Format(time.RFC3339),
		},
	}

	gen, scrapeHits, ghHits := newOfflineGenerator(
		t,
		starsListFixtureHandler(t),
		func(w http.ResponseWriter, r *http.Request) {
			payload, ok := repos[r.URL.Path]
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		},
	)

	dir := t.TempDir()
	cfgPath := writeConfigIn(t, dir, `lists:
  - slug: tools
    title: "Awesome Tools"
    tagline: "Curated from a Star List fixture."
    min_stars: 10
    sources:
      - user: davidcollom
        slug: tools
`)

	out, err := runGenerateWithArgs(t, &options{configPath: cfgPath}, gen)
	require.NoError(t, err)
	require.Empty(t, out)

	require.Equal(t, int32(2), scrapeHits.Load(), "expected page 1 and 404 probe for page 2")
	require.Equal(t, int32(len(repos)), ghHits.Load(), "expected one GitHub API lookup per scraped repository")

	raw, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "\r\n", "generated README must use LF line endings on every platform")

	got := normalizeNewlines(string(raw))
	require.Contains(t, got, "# Awesome Tools\n")
	require.Contains(t, got, "> Curated from a Star List fixture.\n")
	require.Contains(t, got, "## Table of Contents\n")
	require.Contains(t, got, "davidcollom/awesomegen")
	require.Contains(t, got, "Generates Awesome list README files from GitHub Star Lists.")
	require.Contains(t, got, "cli/cli")
	require.Contains(t, got, "GitHub's official command line tool")
	require.Contains(t, got, "golang/go")
	require.Contains(t, got, "The Go programming language")
	require.Contains(t, got, "BSD-3-Clause")

	// Filtered repositories and page navigation links must not appear.
	require.NotContains(t, got, "education/autograding-command-grader")
	require.NotContains(t, got, "BurntSushi/ripgrep")
	require.NotContains(t, got, "topics/awesome")
	require.NotContains(t, got, "marketplace/actions")
	require.Contains(t, got, "Generated by [awesomegen](https://github.com/davidcollom/awesomegen).")
}

func TestCLIEndToEndRefusesToOverwriteExistingREADME(t *testing.T) {
	original := []byte("# Existing Curated List\r\n\r\n- Keep this untouched.\r\n")

	t.Run("all repositories filtered out", func(t *testing.T) {
		pushed := time.Date(2026, time.October, 28, 14, 58, 59, 0, time.UTC)
		gen, scrapeHits, ghHits := newOfflineGenerator(
			t,
			starsListFixtureHandler(t),
			func(w http.ResponseWriter, r *http.Request) {
				name := strings.TrimPrefix(r.URL.Path, "/repos/")
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name":        name,
					"html_url":         "https://github.com/" + name,
					"stargazers_count": 5,
					"archived":         false,
					"pushed_at":        pushed.Format(time.RFC3339),
				})
			},
		)

		dir := t.TempDir()
		cfgPath := writeConfigIn(t, dir, `lists:
  - slug: tools
    title: "Awesome Tools"
    min_stars: 1000
    sources:
      - user: davidcollom
        slug: tools
`)
		readmePath := filepath.Join(dir, "README.md")
		require.NoError(t, os.WriteFile(readmePath, original, 0o600))

		_, err := runGenerateWithArgs(t, &options{configPath: cfgPath}, gen)
		require.Error(t, err)
		require.ErrorContains(t, err, "produced no entries")
		require.ErrorContains(t, err, "refusing to overwrite")
		require.Positive(t, scrapeHits.Load())
		require.Positive(t, ghHits.Load())

		got, readErr := os.ReadFile(readmePath)
		require.NoError(t, readErr)
		require.Equal(t, original, got, "existing README bytes must remain untouched")
	})

	t.Run("all repositories deleted (404)", func(t *testing.T) {
		gen, scrapeHits, ghHits := newOfflineGenerator(
			t,
			starsListFixtureHandler(t),
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			},
		)

		dir := t.TempDir()
		cfgPath := writeConfigIn(t, dir, `lists:
  - slug: tools
    title: "Awesome Tools"
    sources:
      - user: davidcollom
        slug: tools
`)
		readmePath := filepath.Join(dir, "README.md")
		require.NoError(t, os.WriteFile(readmePath, original, 0o600))

		_, err := runGenerateWithArgs(t, &options{configPath: cfgPath}, gen)
		require.Error(t, err)
		require.ErrorContains(t, err, "every repository")
		require.ErrorContains(t, err, "refusing to overwrite")
		require.Positive(t, scrapeHits.Load())
		require.Positive(t, ghHits.Load())

		got, readErr := os.ReadFile(readmePath)
		require.NoError(t, readErr)
		require.Equal(t, original, got, "existing README bytes must remain untouched")
	})

	t.Run("GitHub API rate limit (403)", func(t *testing.T) {
		gen, scrapeHits, ghHits := newOfflineGenerator(
			t,
			starsListFixtureHandler(t),
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			},
		)

		dir := t.TempDir()
		cfgPath := writeConfigIn(t, dir, `lists:
  - slug: tools
    title: "Awesome Tools"
    sources:
      - user: davidcollom
        slug: tools
`)
		readmePath := filepath.Join(dir, "README.md")
		require.NoError(t, os.WriteFile(readmePath, original, 0o600))

		_, err := runGenerateWithArgs(t, &options{configPath: cfgPath}, gen)
		require.Error(t, err)
		require.ErrorContains(t, err, "unknown list")
		require.ErrorContains(t, err, "refusing to overwrite")
		require.Positive(t, scrapeHits.Load())
		require.Positive(t, ghHits.Load())

		got, readErr := os.ReadFile(readmePath)
		require.NoError(t, readErr)
		require.Equal(t, original, got, "existing README bytes must remain untouched")
	})
}
