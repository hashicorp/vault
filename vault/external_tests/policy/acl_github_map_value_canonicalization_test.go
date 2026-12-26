// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package policy

import (
	"fmt"
	"testing"

	"github.com/hashicorp/vault/api"
	credUserpass "github.com/hashicorp/vault/builtin/credential/userpass"
	"github.com/hashicorp/vault/helper/testhelpers/minimal"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

// githubMapDelegatePolicy lets a delegated administrator manage GitHub team and
// user policy mappings, but forbids mapping the "super-admin" policy through
// the "value" field.
const githubMapDelegatePolicy = `
path "auth/github/map/teams/*" {
	capabilities = ["create", "update", "read"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}

path "auth/github/map/users/*" {
	capabilities = ["create", "update", "read"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}
`

// githubMapValueVariants extends policyNameVariants with comma-separated lists.
// The GitHub map stores its policies as one comma-separated string in "value".
func githubMapValueVariants() map[string]string {
	variants := policyNameVariants()
	variants["comma_list_exact"] = "default,super-admin"
	variants["comma_list_mixed_case"] = "default,Super-Admin"
	variants["comma_list_spaced_upper"] = "default, SUPER-ADMIN "
	variants["comma_list_leading_denied"] = "Super-Admin,default"
	return variants
}

// newGitHubMapDelegate enables the GitHub auth method and returns a client that
// holds only the given delegate policy.
func newGitHubMapDelegate(t *testing.T, delegatePolicy string) *api.Client {
	t.Helper()

	cluster := minimal.NewTestSoloCluster(t, nil)
	root := cluster.Cores[0].Client

	require.NoError(t, root.Sys().EnableAuthWithOptions("github", &api.EnableAuthOptions{Type: "github"}))
	require.NoError(t, root.Sys().PutPolicy("super-admin", superAdminPolicy))
	require.NoError(t, root.Sys().PutPolicy("delegate", delegatePolicy))

	secret, err := root.Auth().Token().Create(&api.TokenCreateRequest{
		Policies: []string{"delegate"},
	})
	require.NoError(t, err)
	require.NotNil(t, secret.Auth)

	delegate, err := root.Clone()
	require.NoError(t, err)
	delegate.SetToken(secret.Auth.ClientToken)
	return delegate
}

// TestACLPolicyCanonicalization_GitHubMapValueDenied verifies that a delegated
// administrator cannot bypass a denied_parameters restriction on the GitHub
// map "value" field with a non-canonical spelling of the denied policy. The
// GitHub login path lowercases and trims policy names, so any variant that
// is accepted here is later granted as the denied policy to the mapped users.
func TestACLPolicyCanonicalization_GitHubMapValueDenied(t *testing.T) {
	t.Parallel()

	delegate := newGitHubMapDelegate(t, githubMapDelegatePolicy)

	for _, mapType := range []string{"teams", "users"} {
		for name, value := range githubMapValueVariants() {
			t.Run(mapType+"/"+name, func(t *testing.T) {
				_, err := delegate.Logical().Write(fmt.Sprintf("auth/github/map/%s/denied-%s", mapType, name), map[string]interface{}{
					"value": value,
				})
				require.ErrorContains(t, err, "permission denied", "GitHub %s map value %q must be denied", mapType, value)
			})
		}
	}
}

// TestACLPolicyCanonicalization_GitHubMapValueAllowed verifies that
// canonicalizing the GitHub map "value" field does not over-block: values that
// do not resolve to the denied policy remain assignable.
func TestACLPolicyCanonicalization_GitHubMapValueAllowed(t *testing.T) {
	t.Parallel()

	delegate := newGitHubMapDelegate(t, githubMapDelegatePolicy)

	allowed := map[string]string{
		"other_policy":         "read-only",
		"mixed_case_other":     "Read-Only",
		"comma_list_other":     "default,Read-Only",
		"similar_but_distinct": "super-admin-readonly",
	}

	for _, mapType := range []string{"teams", "users"} {
		for name, value := range allowed {
			t.Run(mapType+"/"+name, func(t *testing.T) {
				_, err := delegate.Logical().Write(fmt.Sprintf("auth/github/map/%s/allowed-%s", mapType, name), map[string]interface{}{
					"value": value,
				})
				require.NoError(t, err, "GitHub %s map value %q should remain assignable", mapType, value)
			})
		}
	}
}

// TestACLPolicyCanonicalization_GitHubMapValueAllowlist verifies that an
// allowed_parameters restriction on the GitHub map "value" field is compared
// in canonical form, matching how other policy-bearing parameters behave: a
// case variant of the allowed policy is accepted and any other policy is not.
func TestACLPolicyCanonicalization_GitHubMapValueAllowlist(t *testing.T) {
	t.Parallel()

	delegate := newGitHubMapDelegate(t, `
path "auth/github/map/teams/*" {
	capabilities = ["create", "update"]
	allowed_parameters = {
		"value" = ["team-a"]
	}
}
`)

	_, err := delegate.Logical().Write("auth/github/map/teams/exact", map[string]interface{}{"value": "team-a"})
	require.NoError(t, err, "the exact allowed policy should be accepted")

	_, err = delegate.Logical().Write("auth/github/map/teams/variant", map[string]interface{}{"value": " Team-A "})
	require.NoError(t, err, "a case and whitespace variant of the allowed policy should be accepted")

	_, err = delegate.Logical().Write("auth/github/map/teams/other", map[string]interface{}{"value": "Super-Admin"})
	require.ErrorContains(t, err, "permission denied", "a policy outside the allowlist must be rejected")
}

// TestACLPolicyCanonicalization_NonGitHubValueStaysCaseSensitive verifies that
// fixing the GitHub map does not turn every parameter named "value" into a
// policy name. On a KV v1 mount, "value" is arbitrary data and must keep its
// exact, case-sensitive matching for both denied_parameters and
// allowed_parameters.
func TestACLPolicyCanonicalization_NonGitHubValueStaysCaseSensitive(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, nil)
	root := cluster.Cores[0].Client

	require.NoError(t, root.Sys().Mount("kv1", &api.MountInput{Type: "kv"}))
	require.NoError(t, root.Sys().PutPolicy("delegate", `
path "kv1/denied/*" {
	capabilities = ["create", "update"]
	denied_parameters = {
		"value" = ["Secret-Value"]
	}
}

path "kv1/allowed/*" {
	capabilities = ["create", "update"]
	allowed_parameters = {
		"value" = ["Exact-Value"]
	}
}
`))

	secret, err := root.Auth().Token().Create(&api.TokenCreateRequest{Policies: []string{"delegate"}})
	require.NoError(t, err)
	require.NotNil(t, secret.Auth)

	delegate, err := root.Clone()
	require.NoError(t, err)
	delegate.SetToken(secret.Auth.ClientToken)

	_, err = delegate.Logical().Write("kv1/denied/exact", map[string]interface{}{"value": "Secret-Value"})
	require.ErrorContains(t, err, "permission denied", "the exact denied value must be rejected")

	_, err = delegate.Logical().Write("kv1/denied/other-case", map[string]interface{}{"value": "secret-value"})
	require.NoError(t, err, "a different-case value is distinct data on a non-GitHub path")

	_, err = delegate.Logical().Write("kv1/allowed/exact", map[string]interface{}{"value": "Exact-Value"})
	require.NoError(t, err, "the exact allowed value must be accepted")

	_, err = delegate.Logical().Write("kv1/allowed/other-case", map[string]interface{}{"value": "exact-value"})
	require.ErrorContains(t, err, "permission denied", "a different-case value must not satisfy a case-sensitive allowlist")
}

// TestACLPolicyCanonicalization_GitHubMapValueCustomMountPath verifies that the
// GitHub map "value" field is canonicalized when the auth method is mounted at
// a non-default, multi-segment path. The check is keyed on the mount type and
// mount point, not on the literal "auth/github/" prefix.
func TestACLPolicyCanonicalization_GitHubMapValueCustomMountPath(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, nil)
	root := cluster.Cores[0].Client

	require.NoError(t, root.Sys().EnableAuthWithOptions("corp/gh", &api.EnableAuthOptions{Type: "github"}))
	require.NoError(t, root.Sys().PutPolicy("super-admin", superAdminPolicy))
	require.NoError(t, root.Sys().PutPolicy("delegate", `
path "auth/corp/gh/map/teams/*" {
	capabilities = ["create", "update"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}

path "auth/corp/gh/map/users/*" {
	capabilities = ["create", "update"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}
`))

	secret, err := root.Auth().Token().Create(&api.TokenCreateRequest{Policies: []string{"delegate"}})
	require.NoError(t, err)
	require.NotNil(t, secret.Auth)

	delegate, err := root.Clone()
	require.NoError(t, err)
	delegate.SetToken(secret.Auth.ClientToken)

	for _, mapType := range []string{"teams", "users"} {
		for name, value := range githubMapValueVariants() {
			t.Run(mapType+"/"+name, func(t *testing.T) {
				_, err := delegate.Logical().Write(fmt.Sprintf("auth/corp/gh/map/%s/denied-%s", mapType, name), map[string]interface{}{
					"value": value,
				})
				require.ErrorContains(t, err, "permission denied", "GitHub %s map value %q must be denied on a custom mount path", mapType, value)
			})
		}
	}
}

// TestACLPolicyCanonicalization_GitHubMapValueOtherPathsStayCaseSensitive
// verifies that "value" is only treated as a policy list on the GitHub policy
// map paths. On a non-GitHub auth mount with a look-alike "map/teams/" path, and
// on a non-map path of a GitHub mount, a case variant of the denied value is
// distinct data and must not be rejected by the ACL layer, while the exact
// denied value still is.
func TestACLPolicyCanonicalization_GitHubMapValueOtherPathsStayCaseSensitive(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, &vault.CoreConfig{
		CredentialBackends: map[string]logical.Factory{
			"userpass": credUserpass.Factory,
		},
	})
	root := cluster.Cores[0].Client

	require.NoError(t, root.Sys().EnableAuthWithOptions("github", &api.EnableAuthOptions{Type: "github"}))
	require.NoError(t, root.Sys().EnableAuthWithOptions("userpass", &api.EnableAuthOptions{Type: "userpass"}))
	require.NoError(t, root.Sys().PutPolicy("delegate", `
path "auth/userpass/map/teams/*" {
	capabilities = ["create", "update"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}

path "auth/github/config" {
	capabilities = ["create", "update"]
	denied_parameters = {
		"value" = ["super-admin"]
	}
}
`))

	secret, err := root.Auth().Token().Create(&api.TokenCreateRequest{Policies: []string{"delegate"}})
	require.NoError(t, err)
	require.NotNil(t, secret.Auth)

	delegate, err := root.Clone()
	require.NoError(t, err)
	delegate.SetToken(secret.Auth.ClientToken)

	for name, path := range map[string]string{
		"non_github_mount_map_path": "auth/userpass/map/teams/example",
		"github_mount_non_map_path": "auth/github/config",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := delegate.Logical().Write(path, map[string]interface{}{"value": "super-admin"})
			require.ErrorContains(t, err, "permission denied", "the exact denied value must be rejected")

			// The request passes the ACL check; any error comes from the backend.
			_, err = delegate.Logical().Write(path, map[string]interface{}{"value": "Super-Admin"})
			if err != nil {
				require.NotContains(t, err.Error(), "permission denied", "a different-case value is distinct data on this path")
			}
		})
	}
}
