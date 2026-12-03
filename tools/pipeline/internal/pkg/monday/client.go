// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	graphql "github.com/hasura/go-graphql-client"
)

const apiURL = "https://api.monday.com/v2"

// DuplicateBoardType is the GraphQL enum for the duplicate_board mutation's
// duplicate_type argument. Implements graphql.GraphQLType so that hasura emits
// "DuplicateBoardType!" in the operation variable declaration rather than
// inferring "String!" from the underlying Go string value.
type DuplicateBoardType string

// GetGraphQLType implements graphql.GraphQLType.
func (DuplicateBoardType) GetGraphQLType() string { return "DuplicateBoardType" }

const (
	// DuplicateBoardWithStructure copies structure only (no items).
	DuplicateBoardWithStructure DuplicateBoardType = "duplicate_board_with_structure"
	// DuplicateBoardWithPulses copies structure and items.
	DuplicateBoardWithPulses DuplicateBoardType = "duplicate_board_with_pulses"
	// DuplicateBoardWithPulsesAndUpdates copies structure, items, and updates.
	DuplicateBoardWithPulsesAndUpdates DuplicateBoardType = "duplicate_board_with_pulses_and_updates"
)

// mondayAuthTransport injects the Monday.com API token into every request.
type mondayAuthTransport struct {
	token string
	base  http.RoundTripper
}

func (t *mondayAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("API-Version", "2024-04")
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// errNoRetryPolicy is returned when a call passes a nil retry policy.
var errNoRetryPolicy = errors.New("monday: retry policy is required")

// Client is the only way to call the Monday.com API. Query and Mutate require
// a retry policy, so every call states whether it is safe to repeat.
type Client struct {
	// gql must only be used by Query and Mutate. TestClientIsOnlyAPIPath
	// fails if any other file in this package touches it.
	gql *graphql.Client
	// retryDelay is the delay between attempts. Zero uses defaultRetryDelay;
	// tests shorten it.
	retryDelay time.Duration
}

// NewClient returns a Monday.com client authenticated with token.
func NewClient(token string) *Client {
	return newClient(newGQLClient(apiURL, token), 0)
}

// newGQLClient builds the authenticated GraphQL client for url. It exists so
// tests can target an httptest server while still exercising NewClient's
// wiring.
func newGQLClient(url, token string) *graphql.Client {
	httpClient := &http.Client{
		Transport: &mondayAuthTransport{token: token},
	}
	return graphql.NewClient(url, httpClient)
}

func newClient(gql *graphql.Client, retryDelay time.Duration) *Client {
	return &Client{gql: gql, retryDelay: retryDelay}
}

// Query runs a GraphQL query, retrying errors accepted by policy.
func (c *Client) Query(ctx context.Context, policy retryPolicy, q any, vars map[string]any) error {
	return c.do(ctx, policy, "query", func() error { return c.gql.Query(ctx, q, vars) })
}

// Mutate runs a GraphQL mutation, retrying errors accepted by policy. Use
// createPolicy for mutations that create objects.
func (c *Client) Mutate(ctx context.Context, policy retryPolicy, m any, vars map[string]any) error {
	return c.do(ctx, policy, "mutation", func() error { return c.gql.Mutate(ctx, m, vars) })
}

func (c *Client) do(ctx context.Context, policy retryPolicy, kind string, fn func() error) error {
	if policy == nil {
		return errNoRetryPolicy
	}
	return doWithRetry(ctx, policy, c.retryDelay, func() error {
		err := fn()
		if err != nil {
			slog.Default().DebugContext(ctx, "monday "+kind+" attempt failed",
				slog.String("error", err.Error()),
			)
		}
		return err
	})
}
