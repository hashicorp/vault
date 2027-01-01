// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package misc

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/vault/helper/testhelpers/minimal"
	vaulthttp "github.com/hashicorp/vault/http"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

// TestHandler_RedirectPreservesQueryParams verifies that double-slash paths in
// redirect responses preserve query parameters in the Location header.
func TestHandler_RedirectPreservesQueryParams(t *testing.T) {
	cases := []struct {
		name         string
		inputPath    string
		wantLocation string
	}{
		{
			name:         "kv double slash preserves multiple query params",
			inputPath:    "/v1/secret//foo?version=1&list=true",
			wantLocation: "/v1/secret/foo?version=1&list=true",
		},
		{
			name:         "sys policies double slash preserves list param",
			inputPath:    "/v1/sys//policies/acl?list=true",
			wantLocation: "/v1/sys/policies/acl?list=true",
		},
		{
			name:         "auth token accessors double slash preserves list param",
			inputPath:    "/v1/auth//token/accessors?list=true",
			wantLocation: "/v1/auth/token/accessors?list=true",
		},
		{
			name:         "deep path with double slash preserves query params",
			inputPath:    "/v1/secret/data//nested/key?version=2",
			wantLocation: "/v1/secret/data/nested/key?version=2",
		},
		{
			name:         "double slash with no query params",
			inputPath:    "/v1/secret//foo",
			wantLocation: "/v1/secret/foo",
		},
		{
			name:         "leading double slash host is collapsed",
			inputPath:    "//attacker.example/path",
			wantLocation: "/attacker.example/path",
		},
		{
			name:         "leading double slash then encoded backslash is escaped",
			inputPath:    "//%5Cexample.com",
			wantLocation: "/%5Cexample.com",
		},
		{
			name:         "lowercase encoded backslash is escaped",
			inputPath:    "//%5cexample.com",
			wantLocation: "/%5Cexample.com",
		},
		{
			name:         "dot segment then encoded backslash is escaped",
			inputPath:    "/./%5Cexample.com",
			wantLocation: "/%5Cexample.com",
		},
		{
			name:         "encoded backslash keeps query params",
			inputPath:    "//%5Cexample.com/path?a=1&b=2",
			wantLocation: "/%5Cexample.com/path?a=1&b=2",
		},
	}

	cluster := minimal.NewTestSoloCluster(t, nil)
	apiClient := cluster.Cores[0].Client

	httpClient := apiClient.CloneConfig().HttpClient
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	addr := apiClient.Address()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, addr+tc.inputPath, nil)
			if err != nil {
				t.Fatalf("failed to build request: %v", err)
			}

			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			if resp.StatusCode != http.StatusTemporaryRedirect {
				t.Fatalf("expected %d, got %d", http.StatusTemporaryRedirect, resp.StatusCode)
			}
			if got := resp.Header.Get("Location"); got != tc.wantLocation {
				t.Fatalf("expected Location %q, got %q", tc.wantLocation, got)
			}
		})
	}
}

// TestHandler_RedirectEscapesLeadingControlChars verifies that a redirect target
// whose second character is a tab, carriage return or line feed has that
// character percent-encoded in the Location header. Browsers strip these
// characters from URLs before parsing, so an unescaped "/<TAB>/example.com"
// would be read as the cross-origin "//example.com".
//
// By default the printable-path check rejects such requests with a 400 before
// they reach the redirect, so this test disables that check, as an operator can
// with disable_printable_check, to exercise the redirect itself.
func TestHandler_RedirectEscapesLeadingControlChars(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		inputPath    string
		wantLocation string
	}{
		{
			name:         "encoded tab is escaped",
			inputPath:    "//%09/example.com",
			wantLocation: "/%09/example.com",
		},
		{
			name:         "encoded line feed is escaped",
			inputPath:    "//%0A/example.com",
			wantLocation: "/%0A/example.com",
		},
		{
			name:         "encoded carriage return is escaped",
			inputPath:    "//%0D/example.com",
			wantLocation: "/%0D/example.com",
		},
		{
			// Only the second character is escaped. The backslash after it is
			// harmless once the tab is no longer a raw, strippable character.
			name:         "encoded tab before backslash escapes only the tab",
			inputPath:    "//%09%5Cexample.com",
			wantLocation: "/%09\\example.com",
		},
		{
			name:         "encoded line feed keeps query params",
			inputPath:    "//%0A/example.com/path?a=1&b=2",
			wantLocation: "/%0A/example.com/path?a=1&b=2",
		},
	}

	cluster := vault.NewTestCluster(t, nil, &vault.TestClusterOptions{
		NumCores:    1,
		HandlerFunc: vaulthttp.Handler,
		DefaultHandlerProperties: vault.HandlerProperties{
			DisablePrintableCheck: true,
		},
	})
	apiClient := cluster.Cores[0].Client

	httpClient := apiClient.CloneConfig().HttpClient
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	addr := apiClient.Address()

	// Browsers drop these characters from URLs before parsing them.
	stripper := strings.NewReplacer("\t", "", "\n", "", "\r", "")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, addr+tc.inputPath, nil)
			require.NoError(t, err)

			resp, err := httpClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()

			require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
			location := resp.Header.Get("Location")
			require.Equal(t, tc.wantLocation, location)

			seen := stripper.Replace(location)
			require.False(t, strings.HasPrefix(seen, "//") || strings.HasPrefix(seen, "/\\"),
				"Location %q would be read by a browser as a network-path reference", location)
		})
	}
}
