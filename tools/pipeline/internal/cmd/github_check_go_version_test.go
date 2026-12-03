// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"testing"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/github"
	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/releases"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// TestGithubCheckGoVersionCmd_RequiredFlags verifies that --repo is enforced
// and the command errors without it.
func TestGithubCheckGoVersionCmd_RequiredFlags(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		wantErr bool
	}{
		"missing --repo": {args: []string{}, wantErr: true},
		"repo set":       {args: []string{"--repo", "vault-enterprise"}, wantErr: false},
	} {
		t.Run(name, func(t *testing.T) {
			checkGoVersionReq = &github.CheckGoVersionReq{}
			cmd := newGithubCheckGoVersionCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestGithubCheckGoVersionCmd_FileFlag verifies that --file defaults to
// .go-version so existing Vault workflows keep their behavior, and that an
// explicit value is passed through to the request.
func TestGithubCheckGoVersionCmd_FileFlag(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"default":  {args: []string{"--repo", "vault-enterprise"}, want: ".go-version"},
		"override": {args: []string{"--repo", "other-repo", "--file", "tools/go-version"}, want: "tools/go-version"},
	} {
		t.Run(name, func(t *testing.T) {
			checkGoVersionReq = &github.CheckGoVersionReq{}
			cmd := newGithubCheckGoVersionCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs(tc.args)

			require.NoError(t, cmd.Execute())
			require.Equal(t, tc.want, checkGoVersionReq.File)
		})
	}
}

// TestBranchesToCheck verifies that positional branch arguments take precedence
// over the branches derived from the versions config, including when
// --include-main is set, and that the config is used when no args are given.
func TestBranchesToCheck(t *testing.T) {
	t.Parallel()

	dec := &releases.DecodeRes{
		Config: &releases.VersionsConfig{
			ActiveVersion: &releases.ActiveVersion{
				Versions: map[string]*releases.Version{"1.21.x": {}},
			},
		},
	}

	for name, tc := range map[string]struct {
		args        []string
		includeMain bool
		want        []string
	}{
		"positional args bypass versions config": {
			args: []string{"main", "release/1.20.x+ent"},
			want: []string{"main", "release/1.20.x+ent"},
		},
		"positional args ignore include-main": {
			args:        []string{"release/1.20.x+ent"},
			includeMain: true,
			want:        []string{"release/1.20.x+ent"},
		},
		"no args uses versions config": {
			want: []string{"release/1.21.x+ent"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, branchesToCheck(tc.args, dec, tc.includeMain))
		})
	}
}

// TestBranchesToCheck_NoVersionsConfig verifies that positional branches work
// in a repository without .release/versions.hcl, where the versions config is
// absent or failed to decode, so the command is usable outside Vault.
func TestBranchesToCheck_NoVersionsConfig(t *testing.T) {
	t.Parallel()

	args := []string{"main", "release/2.x"}

	for name, dec := range map[string]*releases.DecodeRes{
		"nil decode result":     nil,
		"decode without config": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, args, branchesToCheck(args, dec, true))
		})
	}
}
