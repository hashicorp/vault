// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// TestMondayListItemsCmd_FlagParsing verifies that --board-id is required and
// that the optional flags are populated when provided.
func TestMondayListItemsCmd_FlagParsing(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args         []string
		wantErr      bool
		wantIDsOnly  bool
		wantGroupID  string
		wantSubitems bool
		wantName     string
	}{
		"required --board-id missing returns error": {
			args:    []string{"--ids-only"},
			wantErr: true,
		},
		"defaults": {
			args: []string{"--board-id", "1111111111"},
		},
		"all flags set": {
			args:         []string{"--board-id", "1111111111", "--ids-only", "--group-id", "topics", "--include-subitems", "--name", "Item"},
			wantName:     "Item",
			wantIDsOnly:  true,
			wantGroupID:  "topics",
			wantSubitems: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cmd := newMondayListItemsCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			idsOnly, err := cmd.Flags().GetBool("ids-only")
			require.NoError(t, err)
			require.Equal(t, tc.wantIDsOnly, idsOnly)

			groupID, err := cmd.Flags().GetString("group-id")
			require.NoError(t, err)
			require.Equal(t, tc.wantGroupID, groupID)

			name, err := cmd.Flags().GetString("name")
			require.NoError(t, err)
			require.Equal(t, tc.wantName, name)

			subitems, err := cmd.Flags().GetBool("include-subitems")
			require.NoError(t, err)
			require.Equal(t, tc.wantSubitems, subitems)
		})
	}
}
