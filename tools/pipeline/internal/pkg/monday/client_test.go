// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/stretchr/testify/require"
)

// TestClient_UsesGivenPolicy verifies that Query and Mutate retry according
// to the policy passed by the caller rather than a fixed one: the same 503 is
// retried under idempotentPolicy but sent once under createPolicy.
func TestClient_UsesGivenPolicy(t *testing.T) {
	t.Parallel()

	call := map[string]func(context.Context, *Client, retryPolicy) error{
		"Query": func(ctx context.Context, c *Client, p retryPolicy) error {
			var q struct{ Dummy string }
			return c.Query(ctx, p, &q, nil)
		},
		"Mutate": func(ctx context.Context, c *Client, p retryPolicy) error {
			var m struct{ Dummy string }
			return c.Mutate(ctx, p, &m, nil)
		},
	}
	policies := map[string]struct {
		policy    retryPolicy
		wantCalls int32
	}{
		"idempotentPolicy retries 503":    {policy: idempotentPolicy, wantCalls: maxAttempts},
		"createPolicy does not retry 503": {policy: createPolicy, wantCalls: 1},
	}

	for method, fn := range call {
		for name, tc := range policies {
			t.Run(method+"/"+name, func(t *testing.T) {
				t.Parallel()

				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				t.Cleanup(srv.Close)
				c := newClient(graphql.NewClient(srv.URL, srv.Client()), time.Millisecond)

				require.Error(t, fn(context.Background(), c, tc.policy))
				require.Equal(t, tc.wantCalls, calls.Load())
			})
		}
	}
}

// TestClient_RequiresPolicy verifies that a nil policy is rejected before any
// request is sent, so a call cannot skip choosing how it is retried.
func TestClient_RequiresPolicy(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
	}))
	t.Cleanup(srv.Close)
	c := newClient(graphql.NewClient(srv.URL, srv.Client()), time.Millisecond)

	var q struct{ Dummy string }
	require.ErrorIs(t, c.Query(context.Background(), nil, &q, nil), errNoRetryPolicy)
	require.ErrorIs(t, c.Mutate(context.Background(), nil, &q, nil), errNoRetryPolicy)
	require.Zero(t, calls.Load())
}

// TestClientIsOnlyAPIPath verifies that Client.Query and Client.Mutate are the
// only way this package reaches the Monday.com API. Commands share the
// package with Client, so Go visibility cannot hide the raw GraphQL client;
// this test fails if any non-test file other than client.go uses it, builds
// its own, or calls doWithRetry directly.
func TestClientIsOnlyAPIPath(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	fset := token.NewFileSet()
	var violations []string
	for _, name := range files {
		if name == "client.go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)

		graphqlName := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			if path != "github.com/hasura/go-graphql-client" {
				continue
			}
			graphqlName = "graphql"
			if imp.Name != nil {
				graphqlName = imp.Name.Name
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				pkg, isIdent := n.X.(*ast.Ident)
				switch {
				case n.Sel.Name == "gql":
					violations = append(violations, fset.Position(n.Pos()).String()+": uses Client.gql")
				case isIdent && pkg.Name == graphqlName && (n.Sel.Name == "Client" || n.Sel.Name == "NewClient"):
					violations = append(violations, fset.Position(n.Pos()).String()+": uses graphql."+n.Sel.Name)
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "doWithRetry" && name != "retry.go" {
					violations = append(violations, fset.Position(n.Pos()).String()+": calls doWithRetry")
				}
			}
			return true
		})
	}

	require.Empty(t, violations, "call the API through Client.Query or Client.Mutate with a retry policy")
}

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

	client := newClient(newGQLClient(srv.URL, token), 0)

	var q struct {
		Me struct {
			ID string `graphql:"id"`
		} `graphql:"me"`
	}
	require.NoError(t, client.Query(context.Background(), idempotentPolicy, &q, nil))

	require.Equal(t, "Bearer "+token, got.Get("Authorization"))
	require.Equal(t, "2024-04", got.Get("API-Version"))
}
