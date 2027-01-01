// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package vault

import (
	"testing"

	"github.com/hashicorp/vault/internalshared/namespace"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
)

// TestIsGitHubPolicyMapRequest verifies that only requests to the policy maps
// of a builtin GitHub auth mount are treated as policy-bearing, including when
// the mount lives at a custom path or inside a namespace, and that requests
// with unset or mismatched mount details are not.
func TestIsGitHubPolicyMapRequest(t *testing.T) {
	t.Parallel()

	credential := consts.PluginTypeCredential.String()

	tests := []struct {
		name          string
		ns            *namespace.Namespace
		path          string
		mountPoint    string
		mountType     string
		mountClass    string
		externalMount bool
		want          bool
	}{
		{
			name:       "teams map on default mount",
			ns:         namespace.RootNamespace,
			path:       "auth/github/map/teams/dev",
			mountPoint: "auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       true,
		},
		{
			name:       "users map on default mount",
			ns:         namespace.RootNamespace,
			path:       "auth/github/map/users/alice",
			mountPoint: "auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       true,
		},
		{
			name:       "teams map on custom mount path",
			ns:         namespace.RootNamespace,
			path:       "auth/corp/gh/map/teams/dev",
			mountPoint: "auth/corp/gh/",
			mountType:  "github",
			mountClass: credential,
			want:       true,
		},
		{
			name:       "teams map in namespace",
			ns:         &namespace.Namespace{Path: "ns1/"},
			path:       "auth/github/map/teams/dev",
			mountPoint: "ns1/auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       true,
		},
		{
			name:       "teams map in nested namespace on custom mount",
			ns:         &namespace.Namespace{Path: "ns1/ns2/"},
			path:       "auth/corp-gh/map/teams/dev",
			mountPoint: "ns1/ns2/auth/corp-gh/",
			mountType:  "github",
			mountClass: credential,
			want:       true,
		},
		{
			name:       "non-map path on github mount",
			ns:         namespace.RootNamespace,
			path:       "auth/github/config",
			mountPoint: "auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "map prefix without trailing slash",
			ns:         namespace.RootNamespace,
			path:       "auth/github/map/teams",
			mountPoint: "auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "map path nested under another segment",
			ns:         namespace.RootNamespace,
			path:       "auth/github/other/map/teams/dev",
			mountPoint: "auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "request namespace differs from mount namespace",
			ns:         &namespace.Namespace{Path: "ns2/"},
			path:       "auth/github/map/teams/dev",
			mountPoint: "ns1/auth/github/",
			mountType:  "github",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "other auth method with map path",
			ns:         namespace.RootNamespace,
			path:       "auth/okta/map/teams/dev",
			mountPoint: "auth/okta/",
			mountType:  "okta",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "secrets engine of type github",
			ns:         namespace.RootNamespace,
			path:       "github/map/teams/dev",
			mountPoint: "github/",
			mountType:  "github",
			mountClass: consts.PluginTypeSecrets.String(),
			want:       false,
		},
		{
			name:          "external github plugin",
			ns:            namespace.RootNamespace,
			path:          "auth/github/map/teams/dev",
			mountPoint:    "auth/github/",
			mountType:     "github",
			mountClass:    credential,
			externalMount: true,
			want:          false,
		},
		{
			name:       "mount point unset",
			ns:         namespace.RootNamespace,
			path:       "auth/github/map/teams/dev",
			mountType:  "github",
			mountClass: credential,
			want:       false,
		},
		{
			name:       "mount type and class unset",
			ns:         namespace.RootNamespace,
			path:       "auth/github/map/teams/dev",
			mountPoint: "auth/github/",
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &logical.Request{
				Path:       tt.path,
				MountPoint: tt.mountPoint,
				MountType:  tt.mountType,
			}
			req.SetMountClass(tt.mountClass)
			req.SetMountIsExternalPlugin(tt.externalMount)

			require.Equal(t, tt.want, isGitHubPolicyMapRequest(tt.ns, req))
		})
	}
}
