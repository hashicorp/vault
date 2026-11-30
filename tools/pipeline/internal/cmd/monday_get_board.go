// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"fmt"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/monday"
	"github.com/spf13/cobra"
)

func newMondayGetBoardCmd() *cobra.Command {
	req := &monday.GetBoardReq{}

	cmd := &cobra.Command{
		Use:   "get-board --board-id <id>",
		Short: "Get the details of a Monday.com board",
		Long: `Get the details of a Monday.com board.

This command is read-only. It prints the board id, name, state
(active, archived or deleted) and kind, the workspace (id and name), the item
count, the last-updated time, and each column (id, title and type). For a
status column it also prints the label values, so a caller can find the exact,
case-sensitive label to pass to create-item or update-item. When the board has
a subitems column it prints the subitem board id, which is the --board-id to
use when reading or updating subitems.

The board is read in any state, so archived and deleted boards can be
inspected. The command exits non-zero if the board does not exist.

The table output quotes each status label. --format json lists them in the
column's labels field.

  pipeline monday get-board --board-id 123
  pipeline monday get-board --board-id 123 --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			ctx := cmd.Context()

			result, err := req.Run(ctx, mondayCmdState.client)
			if err != nil {
				return fmt.Errorf("getting Monday.com board: %w", err)
			}

			switch rootCfg.format {
			case "json":
				b, err := result.ToJSON()
				if err != nil {
					return err
				}
				fmt.Println(string(b))
			default:
				fmt.Println(result.ToTable().Render())
			}

			return nil
		},
	}
	cmd.Flags().StringVar(&req.BoardID, "board-id", "", "Monday.com id of the board to read")

	_ = cmd.MarkFlagRequired("board-id")

	return cmd
}
