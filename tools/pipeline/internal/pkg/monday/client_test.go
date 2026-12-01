// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMondayAuthTransport_RoundTrip verifies that the transport sends the
// Authorization and API-Version headers on the wire and does not mutate the
// caller's request, which http.RoundTripper implementations must not do.
func TestMondayAuthTransport_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		token string
	}{
		"plain token":        {token: "test-token"},
		"token with symbols": {token: "eyJhbGciOi.abc_def-123=="},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Clone()
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			client := &http.Client{Transport: &mondayAuthTransport{token: tc.token}}

			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
			require.NoError(t, err)
			req.Header.Set("X-Caller", "kept")

			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			require.Equal(t, "Bearer "+tc.token, got.Get("Authorization"))
			require.Equal(t, "2024-04", got.Get("API-Version"))
			require.Equal(t, "kept", got.Get("X-Caller"))

			// The transport must work on a clone, leaving the caller's request untouched.
			require.Empty(t, req.Header.Values("Authorization"))
			require.Empty(t, req.Header.Values("API-Version"))
			require.Equal(t, "kept", req.Header.Get("X-Caller"))
		})
	}
}

// TestNewClient_SendsAuthHeaders verifies that a client built by the same
// constructor NewClient uses sends the auth headers on a real GraphQL request.
func TestNewClient_SendsAuthHeaders(t *testing.T) {
	t.Parallel()

	const token = "graphql-token"

	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"me":{"id":"1"}}}`))
	}))
	t.Cleanup(srv.Close)

	client := newClient(srv.URL, token)

	var q struct {
		Me struct {
			ID string `graphql:"id"`
		} `graphql:"me"`
	}
	require.NoError(t, client.Query(context.Background(), &q, nil))

	require.Equal(t, "Bearer "+token, got.Get("Authorization"))
	require.Equal(t, "2024-04", got.Get("API-Version"))
}
