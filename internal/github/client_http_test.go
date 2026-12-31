package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-github/v55/github"
	"github.com/stretchr/testify/require"
)

// newTestClient starts an httptest server and returns a RESTClient whose
// go-github client points at it, keeping all requests offline.
func newTestClient(t *testing.T, token string, handler http.HandlerFunc) *RESTClient {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	c := New(token)
	baseURL, err := url.Parse(srv.URL + "/")
	require.NoError(t, err)
	c.client.BaseURL = baseURL
	return c
}

func TestNewConfiguresHTTPClient(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
	}{
		{name: "unauthenticated", token: ""},
		{name: "authenticated", token: "ghp_test_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(tc.token)
			require.NotNil(t, c)
			require.NotNil(t, c.client)

			hc := c.client.Client()
			require.NotNil(t, hc)
			require.Equal(t, RequestTimeout, hc.Timeout)
			require.NotNil(t, hc.CheckRedirect)

			// Verify the wired redirect policy actually refuses cross-host redirects.
			origURL, err := url.Parse("https://api.github.com/repos/cli/cli")
			require.NoError(t, err)
			otherURL, err := url.Parse("https://attacker.example/repos/cli/cli")
			require.NoError(t, err)
			err = hc.CheckRedirect(
				&http.Request{URL: otherURL},
				[]*http.Request{{URL: origURL}},
			)
			require.Error(t, err)
		})
	}
}

func TestGetRepoUnauthenticated(t *testing.T) {
	pushed := time.Date(2026, time.October, 28, 14, 58, 59, 0, time.UTC)

	var gotMethod, gotPath, gotAuth string
	c := newTestClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"full_name":        "davidcollom/awesomegen",
			"html_url":         "https://github.com/davidcollom/awesomegen",
			"description":      "Generates Awesome list README files from GitHub Star Lists.",
			"stargazers_count": 42,
			"license":          map[string]any{"spdx_id": "MIT"},
			"topics":           []string{"awesome-list", "go"},
			"archived":         true,
			"pushed_at":        pushed.Format(time.RFC3339),
		})
	})

	meta, err := c.GetRepo(context.Background(), "davidcollom/awesomegen")
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, "/repos/davidcollom/awesomegen", gotPath)
	require.Empty(t, gotAuth, "unauthenticated requests must not send an Authorization header")

	require.Equal(t, RepoMeta{
		FullName:    "davidcollom/awesomegen",
		URL:         "https://github.com/davidcollom/awesomegen",
		Description: "Generates Awesome list README files from GitHub Star Lists.",
		Stars:       42,
		License:     "MIT",
		Topics:      []string{"awesome-list", "go"},
		Archived:    true,
		PushedAt:    pushed,
	}, meta)
}

func TestGetRepoAuthenticated(t *testing.T) {
	const token = "ghp_secret_test_token"

	var gotAuth string
	c := newTestClient(t, token, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"full_name": "cli/cli",
		})
	})

	meta, err := c.GetRepo(context.Background(), "cli/cli")
	require.NoError(t, err)
	require.Equal(t, "Bearer "+token, gotAuth)
	require.Equal(t, "cli/cli", meta.FullName)
}

func TestGetRepoLicenseMapping(t *testing.T) {
	cases := []struct {
		name    string
		license any
		want    string
	}{
		{name: "standard SPDX ID is kept", license: map[string]any{"spdx_id": "MIT"}, want: "MIT"},
		{name: "NOASSERTION is cleared", license: map[string]any{"spdx_id": "NOASSERTION"}, want: ""},
		{name: "nil license is empty", license: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "cli/cli",
					"license":   tc.license,
				})
			})

			meta, err := c.GetRepo(context.Background(), "cli/cli")
			require.NoError(t, err)
			require.Equal(t, tc.want, meta.License)
		})
	}
}

func TestGetRepoRateLimit(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})

	_, err := c.GetRepo(context.Background(), "cli/cli")
	require.Error(t, err)
	require.False(t, IsNotFound(err), "a 403 rate limit must not be reported as not found")
}

func TestGetRepoNotFound(t *testing.T) {
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})

	_, err := c.GetRepo(context.Background(), "owner/deleted-repo")
	require.Error(t, err)
	require.True(t, IsNotFound(err), "a 404 response must be reported as not found")
}

func TestGetRepoNonJSONResponse(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{
			name:        "200 with HTML body",
			status:      http.StatusOK,
			contentType: "text/html; charset=utf-8",
			body:        "<html><body>not json</body></html>",
		},
		{
			name:        "502 with plain text body",
			status:      http.StatusBadGateway,
			contentType: "text/plain",
			body:        "bad gateway",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			_, err := c.GetRepo(context.Background(), "cli/cli")
			require.Error(t, err)
			require.False(t, IsNotFound(err))
		})
	}
}

func TestGetRepoRejectsInvalidOwnerRepoBeforeRequest(t *testing.T) {
	var hits atomic.Int32
	c := newTestClient(t, "", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})

	for _, in := range []string{"", "no-slash", "../etc", "owner/..", "owner/repo/extra"} {
		_, err := c.GetRepo(context.Background(), in)
		require.Error(t, err, "expected %q to be rejected", in)
	}
	require.Zero(t, hits.Load(), "invalid owner/repo identifiers must be rejected before sending a request")
}

func TestIsNotFound(t *testing.T) {
	notFound := &github.ErrorResponse{
		Response: &http.Response{StatusCode: http.StatusNotFound},
		Message:  "Not Found",
	}

	require.False(t, IsNotFound(nil))
	require.False(t, IsNotFound(errors.New("plain error")))
	require.False(t, IsNotFound(&github.ErrorResponse{Response: nil, Message: "no response"}))
	require.False(t, IsNotFound(&github.ErrorResponse{
		Response: &http.Response{StatusCode: http.StatusForbidden},
		Message:  "API rate limit exceeded",
	}))
	require.True(t, IsNotFound(notFound))
	require.True(t, IsNotFound(fmt.Errorf("wrapped: %w", notFound)))
}
