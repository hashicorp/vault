// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/stretchr/testify/require"
)

// TestRetryPolicies verifies how every retry policy classifies an error. This
// is the single place where retry classification is tested: per-command tests
// do not repeat it. Both policies retry rate limits (429) and complexity-budget
// errors, which Monday.com rejects before executing. Only the idempotent
// policy also retries 5xx, because a 5xx on a create may follow a committed
// write and a retry would duplicate it. Neither retries 400/401/403 or other
// GraphQL errors.
func TestRetryPolicies(t *testing.T) {
	t.Parallel()

	// networkErrFor returns the error the hasura client produces for a reply
	// with statusCode, since graphql.NetworkError cannot be constructed
	// directly.
	networkErrFor := func(t *testing.T, statusCode int) error {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(statusCode)
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())
		var q struct{ Dummy string }
		return c.Query(context.Background(), &q, nil)
	}
	network := func(status int) func(*testing.T) error {
		return func(t *testing.T) error { return networkErrFor(t, status) }
	}
	gql := func(msg string) func(*testing.T) error {
		return func(*testing.T) error { return graphql.Errors{{Message: msg}} }
	}

	for name, tc := range map[string]struct {
		err            func(t *testing.T) error
		wantIdempotent bool
		wantCreate     bool
	}{
		"nil":               {err: func(*testing.T) error { return nil }},
		"generic error":     {err: func(*testing.T) error { return errors.New("boom") }},
		"HTTP 429":          {err: network(429), wantIdempotent: true, wantCreate: true},
		"HTTP 500":          {err: network(500), wantIdempotent: true},
		"HTTP 502":          {err: network(502), wantIdempotent: true},
		"HTTP 503":          {err: network(503), wantIdempotent: true},
		"HTTP 504":          {err: network(504), wantIdempotent: true},
		"HTTP 400":          {err: network(400)},
		"HTTP 401":          {err: network(401)},
		"HTTP 403":          {err: network(403)},
		"complexity budget": {err: gql("Complexity budget exhausted, retry after 10 seconds"), wantIdempotent: true, wantCreate: true},
		"complexity wrapped": {err: func(*testing.T) error {
			return errors.Join(errors.New("ctx"), graphql.Errors{{Message: "complexity budget exceeded"}})
		}, wantIdempotent: true, wantCreate: true},
		"not authenticated": {err: gql("Not authenticated")},
		"item not found":    {err: gql("Item not found")},
		"user unauthorized": {err: gql("User unauthorized to perform action")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tc.err(t)
			require.Equal(t, tc.wantIdempotent, idempotentPolicy(err), "idempotentPolicy")
			require.Equal(t, tc.wantCreate, createPolicy(err), "createPolicy")
		})
	}
}

// TestDoWithRetry verifies that doWithRetry applies the policy it is given:
// retryable errors are retried until success or maxAttempts, errors the policy
// rejects are returned after one attempt, and the last error is surfaced.
func TestDoWithRetry(t *testing.T) {
	t.Parallel()

	retryable := graphql.Errors{{Message: "Complexity budget exhausted"}}
	fatal := graphql.Errors{{Message: "Not authenticated"}}

	for name, tc := range map[string]struct {
		failWith  error // returned on every attempt before succeedAt
		succeedAt int   // 1-based attempt that succeeds; 0 means never
		wantCalls int
		wantErr   bool
	}{
		"success on first attempt":           {succeedAt: 1, wantCalls: 1},
		"success after two failures":         {failWith: retryable, succeedAt: 3, wantCalls: 3},
		"exhausts attempts":                  {failWith: retryable, wantCalls: maxAttempts, wantErr: true},
		"non-retryable error is not retried": {failWith: fatal, wantCalls: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			err := doWithRetry(context.Background(), idempotentPolicy, time.Millisecond, func() error {
				calls++
				if tc.succeedAt != 0 && calls >= tc.succeedAt {
					return nil
				}
				return tc.failWith
			})

			require.Equal(t, tc.wantCalls, calls)
			if tc.wantErr {
				require.ErrorContains(t, err, tc.failWith.Error(), "last error must be surfaced")
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestDoWithRetry_UsesGivenPolicy verifies that doWithRetry consults the
// policy passed in rather than a fixed one: the same 5xx is retried under
// idempotentPolicy but sent once under createPolicy.
func TestDoWithRetry_UsesGivenPolicy(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		policy    retryPolicy
		wantCalls int
	}{
		"idempotentPolicy retries 503": {policy: idempotentPolicy, wantCalls: maxAttempts},
		"createPolicy does not":        {policy: createPolicy, wantCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			c := graphql.NewClient(srv.URL, srv.Client())

			err := doWithRetry(context.Background(), tc.policy, time.Millisecond, func() error {
				var q struct{ Dummy string }
				return c.Query(context.Background(), &q, nil)
			})

			require.Error(t, err)
			require.Equal(t, tc.wantCalls, calls)
		})
	}
}

// TestDoWithRetry_ContextCancel verifies that cancelling the context stops
// retrying immediately instead of waiting out the retry delay.
func TestDoWithRetry_ContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := doWithRetry(ctx, idempotentPolicy, time.Hour, func() error {
		calls++
		cancel()
		return graphql.Errors{{Message: "Complexity budget exhausted"}}
	})

	require.Error(t, err)
	require.Equal(t, 1, calls)
}
