// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package mountsauthtune

import (
	"fmt"
	"net/http"
	"testing"

	kv "github.com/hashicorp/vault-plugin-secrets-kv"
	"github.com/hashicorp/vault/api"
	credUserpass "github.com/hashicorp/vault/builtin/credential/userpass"
	vaulthttp "github.com/hashicorp/vault/http"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

// TestMountsAuthTuneDescendantPathDoesNotTuneParent verifies that a tune
// request for a path below an existing auth mount (for example
// sys/mounts/auth/team/nonexistent/tune) neither reads nor modifies the parent
// auth mount. The router picks mounts by longest prefix, so such a path used to
// resolve to the parent mount and act on it, even though the caller's ACL never
// granted access to the parent's tune path. The request must now fail for both
// a child-only token that holds sudo and for the root token, while the exact
// mount path keeps working.
func TestMountsAuthTuneDescendantPathDoesNotTuneParent(t *testing.T) {
	t.Parallel()

	cluster := vault.NewTestCluster(t, &vault.CoreConfig{
		CredentialBackends: map[string]logical.Factory{
			"userpass": credUserpass.Factory,
		},
	}, &vault.TestClusterOptions{
		HandlerFunc: vaulthttp.Handler,
		NumCores:    1,
	})
	rootClient := cluster.Cores[0].Client

	require.NoError(t, rootClient.Sys().EnableAuthWithOptions("team", &api.EnableAuthOptions{
		Type: "userpass",
	}))
	before, err := rootClient.Logical().Read("sys/auth/team/tune")
	require.NoError(t, err)
	require.NotNil(t, before)

	descendantPaths := []string{
		"sys/mounts/auth/team/nonexistent/tune",
		"sys/auth/team/nonexistent/tune",
	}
	require.NoError(t, rootClient.Sys().PutPolicy("child-tune", fmt.Sprintf(`
path %q {
	capabilities = ["read", "update", "sudo"]
}
path %q {
	capabilities = ["read", "update", "sudo"]
}
`, descendantPaths[0], descendantPaths[1])))
	token, err := rootClient.Auth().Token().Create(&api.TokenCreateRequest{
		Policies:        []string{"child-tune"},
		NoDefaultPolicy: true,
	})
	require.NoError(t, err)
	childClient, err := rootClient.Clone()
	require.NoError(t, err)
	childClient.SetToken(token.Auth.ClientToken)

	for _, client := range []*api.Client{childClient, rootClient} {
		for _, path := range descendantPaths {
			_, err := client.Logical().Write(path, map[string]interface{}{
				"audit_non_hmac_request_keys": "password",
				"user_lockout_config": map[string]interface{}{
					"lockout_disable": true,
				},
			})
			require.ErrorContains(t, err, "no mount entry found", "write to %s", path)
			_, err = client.Logical().Read(path)
			// The read handler masks its error as "invalid request", so assert on the
			// 400 status, which an ACL denial (403) can't produce.
			var respErr *api.ResponseError
			require.ErrorAs(t, err, &respErr, "read of %s", path)
			require.Equal(t, http.StatusBadRequest, respErr.StatusCode, "read of %s", path)
		}
	}

	_, err = childClient.Logical().Write("sys/mounts/auth/team/tune", map[string]interface{}{
		"max_lease_ttl": "3h",
	})
	require.ErrorContains(t, err, logical.ErrPermissionDenied.Error())

	after, err := rootClient.Logical().Read("sys/auth/team/tune")
	require.NoError(t, err)
	require.NotNil(t, after)
	require.Equal(t, before.Data, after.Data)
	require.NotContains(t, after.Data, "audit_non_hmac_request_keys")

	// Positive control: the exact mount path can still be tuned.
	_, err = rootClient.Logical().Write("sys/mounts/auth/team/tune", map[string]interface{}{
		"max_lease_ttl": "3h",
	})
	require.NoError(t, err)
}

// TestMountsTuneDescendantPathDoesNotTuneParentSecretsEngine verifies that a
// tune request for a path below an existing secrets engine mount (for example
// sys/mounts/team/kv/nonexistent/tune) neither reads nor modifies the parent
// mount. The router picks mounts by longest prefix, so such a path used to
// resolve to the parent mount and act on it, even though the caller's ACL never
// granted access to the parent's tune path. The request must now fail for both
// a child-only token that holds sudo and for the root token, while the exact
// mount path keeps working.
func TestMountsTuneDescendantPathDoesNotTuneParentSecretsEngine(t *testing.T) {
	t.Parallel()

	cluster := vault.NewTestCluster(t, &vault.CoreConfig{
		LogicalBackends: map[string]logical.Factory{
			"kv": kv.Factory,
		},
	}, &vault.TestClusterOptions{
		HandlerFunc: vaulthttp.Handler,
		NumCores:    1,
	})
	rootClient := cluster.Cores[0].Client

	require.NoError(t, rootClient.Sys().Mount("team/kv", &api.MountInput{Type: "kv"}))
	before, err := rootClient.Logical().Read("sys/mounts/team/kv/tune")
	require.NoError(t, err)
	require.NotNil(t, before)

	const descendantPath = "sys/mounts/team/kv/nonexistent/tune"
	require.NoError(t, rootClient.Sys().PutPolicy("kv-child-tune", fmt.Sprintf(`
path %q {
	capabilities = ["read", "update", "sudo"]
}
`, descendantPath)))
	token, err := rootClient.Auth().Token().Create(&api.TokenCreateRequest{
		Policies:        []string{"kv-child-tune"},
		NoDefaultPolicy: true,
	})
	require.NoError(t, err)
	childClient, err := rootClient.Clone()
	require.NoError(t, err)
	childClient.SetToken(token.Auth.ClientToken)

	for _, client := range []*api.Client{childClient, rootClient} {
		_, err := client.Logical().Write(descendantPath, map[string]interface{}{
			"max_lease_ttl": "3h",
		})
		require.ErrorContains(t, err, "no mount entry found")
		_, err = client.Logical().Read(descendantPath)
		var respErr *api.ResponseError
		require.ErrorAs(t, err, &respErr)
		require.Equal(t, http.StatusBadRequest, respErr.StatusCode)
	}

	after, err := rootClient.Logical().Read("sys/mounts/team/kv/tune")
	require.NoError(t, err)
	require.NotNil(t, after)
	require.Equal(t, before.Data, after.Data)

	// Positive control: the exact mount path can still be tuned.
	_, err = rootClient.Logical().Write("sys/mounts/team/kv/tune", map[string]interface{}{
		"max_lease_ttl": "3h",
	})
	require.NoError(t, err)
	resp, err := rootClient.Logical().Read("sys/mounts/team/kv/tune")
	require.NoError(t, err)
	require.Equal(t, "10800", fmt.Sprint(resp.Data["max_lease_ttl"]))
}
