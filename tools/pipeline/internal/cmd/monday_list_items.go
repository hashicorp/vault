// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"fmt"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/monday"
	"github.com/spf13/cobra"
)

func newMondayListItemsCmd() *cobra.Command {
	req := &monday.ListItemsReq{}

	cmd := &cobra.Command{
		Use:   "list-items --board-id <id> [--ids-only] [--group-id <id>] [--name <name>] [--include-subitems]",
		Short: "List the items on a Monday.com board",
		Long: `List the items on a Monday.com board.

This command is read-only. It returns every item on the board, following the
API cursor until it is exhausted, and prints an empty list for an empty board.
It exits non-zero if the board is not found.

By default it prints each item's id, name, group, state and the text of each
column value (status, owner, dates). With --ids-only it prints only the item
ids, one per line in table mode or a JSON array of strings with --format json,
and the API is not asked for names or column values. Use it to feed ids into
another command.

--group-id limits the list to one group. --name limits it to items whose name
equals the given name exactly, which lists every duplicate. Subitems live on
their own board, so they are not listed by default. Run the command with the
subitem board's id, or pass --include-subitems to list each item's subitems
after it. With --name, subitems are not listed.

  pipeline monday list-items --board-id 123
  pipeline monday list-items --board-id 123 --group-id topics --format json
  pipeline monday list-items --board-id 123 --ids-only
  pipeline monday list-items --board-id 123 --name "Release checklist" --ids-only`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			ctx := cmd.Context()

			result, err := req.Run(ctx, mondayCmdState.client)
			if err != nil {
				return fmt.Errorf("listing Monday.com items: %w", err)
			}

			switch rootCfg.format {
			case "json":
				b, err := result.ToJSON()
				if err != nil {
					return err
				}
				fmt.Println(string(b))
			default:
				if out := result.ToTable().Render(); out != "" {
					fmt.Println(out)
				}
			}

			return nil
		},
	}
	cmd.Flags().StringVar(&req.BoardID, "board-id", "", "Monday.com id of the board to list. For subitems, the subitem board's id")
	cmd.Flags().BoolVar(&req.IDsOnly, "ids-only", false, "Print only the item ids: one per line, or a JSON array with --format json")
	cmd.Flags().StringVar(&req.GroupID, "group-id", "", "Only list the items in this group id")
	cmd.Flags().StringVar(&req.Name, "name", "", "Only list the items whose name equals this exactly")
	cmd.Flags().BoolVar(&req.IncludeSubitems, "include-subitems", false, "Also list the subitems of each item")

	_ = cmd.MarkFlagRequired("board-id")

	return cmd
}
