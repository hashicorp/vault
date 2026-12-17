// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/monday"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// TestMondayGetBoardCmd_FlagParsing verifies that --board-id is required and
// is populated when provided.
func TestMondayGetBoardCmd_FlagParsing(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args        []string
		wantBoardID string
		wantErr     bool
	}{
		"required --board-id missing returns error": {
			args:    []string{},
			wantErr: true,
		},
		"--board-id set": {
			args:        []string{"--board-id", "1111111111"},
			wantBoardID: "1111111111",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cmd := newMondayGetBoardCmd()
			cmd.RunE = func(cmd *cobra.Command, args []string) error { return nil }
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			boardID, err := cmd.Flags().GetString("board-id")
			require.NoError(t, err)
			require.Equal(t, tc.wantBoardID, boardID)
		})
	}
}

// TestMondayGetBoardRes_ToTable verifies that ToTable renders the board
// details, the quoted status labels (so whitespace and case are visible) and
// the subitem board id.
func TestMondayGetBoardRes_ToTable(t *testing.T) {
	t.Parallel()

	res := &monday.GetBoardRes{
		BoardID:        "1111111111",
		Name:           "Release",
		State:          "active",
		BoardKind:      "public",
		WorkspaceID:    "9001",
		WorkspaceName:  "Vault",
		ItemsCount:     7,
		SubitemBoardID: "4444444444",
		UpdatedAt:      "2026-05-01T10:00:00Z",
		Columns: []monday.BoardColumn{
			{ID: "status", Title: "Status", Type: "status", Labels: []string{"Working on it", "Done"}},
		},
	}

	output := res.ToTable().Render()
	for _, want := range []string{
		"1111111111", "Release", "active", "public", "9001", "Vault", "4444444444",
		"2026-05-01T10:00:00Z", "Status (status)", `"Working on it", "Done"`,
	} {
		require.Contains(t, output, want)
	}
}

// TestMondayGetBoardRes_ToJSON verifies the JSON field names, that status
// labels are nested under their column, and that labels are omitted for a
// column that has none.
func TestMondayGetBoardRes_ToJSON(t *testing.T) {
	t.Parallel()

	res := &monday.GetBoardRes{
		BoardID:       "1111111111",
		Name:          "Release",
		State:         "active",
		BoardKind:     "public",
		WorkspaceID:   "9001",
		WorkspaceName: "Vault",
		ItemsCount:    7,
		UpdatedAt:     "2026-05-01T10:00:00Z",
		Columns: []monday.BoardColumn{
			{ID: "name", Title: "Name", Type: "name"},
			{ID: "status", Title: "Status", Type: "status", Labels: []string{"Done"}},
		},
	}

	b, err := res.ToJSON()
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.NewDecoder(bytes.NewReader(b)).Decode(&got))
	require.Equal(t, map[string]any{
		"board_id":         "1111111111",
		"name":             "Release",
		"state":            "active",
		"board_kind":       "public",
		"workspace_id":     "9001",
		"workspace_name":   "Vault",
		"items_count":      float64(7),
		"subitem_board_id": "",
		"updated_at":       "2026-05-01T10:00:00Z",
		"columns": []any{
			map[string]any{"id": "name", "title": "Name", "type": "name"},
			map[string]any{"id": "status", "title": "Status", "type": "status", "labels": []any{"Done"}},
		},
	}, got)
}
