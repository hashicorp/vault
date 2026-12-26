// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/helper/testhelpers/minimal"
	"github.com/hashicorp/vault/internalshared/namespace"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/sdk/physical/inmem"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

// TestPassthroughHeaders_Authorization_RoleResolution verifies that quota role
// resolution hides Vault tokens while preserving credentials used by auth plugins.
func TestPassthroughHeaders_Authorization_RoleResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		vaultToken        bool
		customVaultToken  bool
		bearerToken       string
		bearerScheme      string
		tokenHeader       string
		secondVaultToken  bool
		secondCustomToken bool
		secondBearerToken string
		failTokenLookup   bool
	}{
		{name: "vault token is stripped", vaultToken: true},
		{name: "vault token with lowercase bearer is stripped", vaultToken: true, bearerScheme: "bearer"},
		{name: "vault token with mixed case bearer is stripped", vaultToken: true, bearerScheme: "bEaReR"},
		{name: "legacy service token is stripped", vaultToken: true, bearerToken: "s.legacy-token"},
		{name: "batch token is stripped", vaultToken: true, bearerToken: "hvb.batch-token"},
		{name: "legacy batch token is stripped", vaultToken: true, bearerToken: "b.legacy-batch-token"},
		{name: "custom ID vault token is stripped", customVaultToken: true},
		{name: "custom ID vault token is withheld on lookup failure", customVaultToken: true, failTokenLookup: true},
		{name: "non-vault bearer is kept"},
		{name: "vault token after external bearer is stripped", secondVaultToken: true},
		{name: "custom ID vault token after external bearer is stripped", secondCustomToken: true},
		{name: "external bearer after vault token is kept", vaultToken: true, secondBearerToken: "external-bearer"},
		{name: "vault token with vault header is stripped", vaultToken: true, tokenHeader: "valid"},
		{name: "non-vault bearer with vault header is kept", tokenHeader: "valid"},
		{name: "vault token with invalid vault header is stripped", vaultToken: true, tokenHeader: "invalid-token"},
		{name: "non-vault bearer with invalid vault header is kept", tokenHeader: "invalid-token"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			authNoop := &vault.NoopBackend{
				Login:       []string{"login"},
				BackendType: logical.TypeCredential,
				RequestHandler: func(ctx context.Context, req *logical.Request) (*logical.Response, error) {
					if req.Operation == logical.ResolveRoleOperation {
						return logical.ResolveRoleResponse("test-role")
					}
					return &logical.Response{}, nil
				},
			}
			coreConfig := &vault.CoreConfig{
				CredentialBackends: map[string]logical.Factory{
					"noop": func(ctx context.Context, config *logical.BackendConfig) (logical.Backend, error) {
						return authNoop, nil
					},
				},
			}
			var storage *inmem.InmemBackend
			if test.failTokenLookup {
				backend, err := inmem.NewInmem(nil, hclog.NewNullLogger())
				require.NoError(t, err)
				storage = backend.(*inmem.InmemBackend)
				coreConfig.Physical = storage
				coreConfig.DisableCache = true
			}
			cluster := minimal.NewTestSoloCluster(t, coreConfig)
			client := cluster.Cores[0].Client

			err := client.Sys().EnableAuthWithOptions("bar", &api.EnableAuthOptions{
				Type: "noop",
				Config: api.AuthConfigInput{
					PassthroughRequestHeaders: []string{"Authorization"},
				},
			})
			require.NoError(t, err)

			_, err = client.Logical().Write("sys/quotas/rate-limit/role-quota", map[string]interface{}{
				"path": "auth/bar/",
				"role": "test-role",
				"rate": 1000,
			})
			require.NoError(t, err)

			customToken := ""
			if test.customVaultToken || test.secondCustomToken {
				secret, err := client.Auth().Token().Create(&api.TokenCreateRequest{ID: "quota-resolution-custom-token"})
				require.NoError(t, err)
				customToken = secret.Auth.ClientToken
			}

			bearer := "Bearer not-a-valid-vault-token"
			expected := []string{bearer, "Basic dXNlcjpwYXNz"}
			if test.vaultToken {
				scheme := "Bearer"
				if test.bearerScheme != "" {
					scheme = test.bearerScheme
				}
				bearer = scheme + " " + cluster.RootToken
				expected = []string{"Basic dXNlcjpwYXNz"}
			}
			if test.customVaultToken {
				bearer = "Bearer " + customToken
				expected = []string{"Basic dXNlcjpwYXNz"}
			}
			if test.bearerToken != "" {
				bearer = "Bearer " + test.bearerToken
			}
			authorization := []string{bearer}
			if test.secondVaultToken {
				authorization = append(authorization, "Bearer "+cluster.RootToken)
			}
			if test.secondCustomToken {
				authorization = append(authorization, "Bearer "+customToken)
			}
			if test.secondBearerToken != "" {
				authorization = append(authorization, "Bearer "+test.secondBearerToken)
				if test.vaultToken || test.customVaultToken {
					expected = []string{"Bearer " + test.secondBearerToken, "Basic dXNlcjpwYXNz"}
				} else {
					expected = append(expected, "Bearer "+test.secondBearerToken)
				}
			}
			authorization = append(authorization, "Basic dXNlcjpwYXNz")

			authNoop.Lock()
			start := len(authNoop.Requests)
			authNoop.Unlock()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, client.Address()+"/v1/auth/bar/login", strings.NewReader(`{"role":"test-role"}`))
			require.NoError(t, err)
			req.Header["Authorization"] = authorization
			if test.tokenHeader == "valid" {
				req.Header.Set("X-Vault-Token", cluster.RootToken)
			} else if test.tokenHeader != "" {
				req.Header.Set("X-Vault-Token", test.tokenHeader)
			}
			if test.failTokenLookup {
				// Fail reads only during role resolution, not during HTTP request setup.
				storage.FailGet(true)
				role := cluster.Cores[0].DetermineRoleFromLoginRequestFromReader(
					namespace.RootContext(t.Context()), "auth/bar/", req.Body, nil, req.Header,
				)
				storage.FailGet(false)
				require.Equal(t, "test-role", role)
				require.NoError(t, req.Body.Close())
			} else {
				resp, err := client.CloneConfig().HttpClient.Do(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}

			authNoop.Lock()
			defer authNoop.Unlock()
			seen := false
			for _, request := range authNoop.Requests[start:] {
				if request.Operation == logical.ResolveRoleOperation {
					seen = true
					require.Equal(t, expected, request.Headers["Authorization"], "unexpected headers for resolve-role")
				}
			}
			require.True(t, seen, "expected the plugin to receive a resolve-role request")
		})
	}
}
