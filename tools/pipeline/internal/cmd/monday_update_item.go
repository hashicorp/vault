// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"fmt"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/monday"
	"github.com/spf13/cobra"
)

func newMondayUpdateItemCmd() *cobra.Command {
	req := &monday.UpdateItemReq{}
	var githubOutput bool

	cmd := &cobra.Command{
		Use:   "update-item --board-id <id> --item-id <id> (--column-id <id> --value <value> | --column-values <json>)",
		Short: "Change the value of one or more columns on a Monday.com board",
		Long: `Change the value of one or more columns on a Monday.com item.

Use --column-id with --value to set a single column to a simple string (for
example a status label, which is case-sensitive). Use --column-values to set
any column type, several at once, from a JSON object keyed by column id:

  --column-values '{"status": {"label": "Done"}, "date_mm1kazjt": {"date": "2026-11-06"}}'

A People column takes user ids, not names or emails:

  --column-values '{"person": {"personsAndTeams": [{"id": 123, "kind": "person"}]}}'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			ctx := cmd.Context()

			result, err := req.Run(ctx, mondayCmdState.client)
			if err != nil {
				return fmt.Errorf("updating Monday board column: %w", err)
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

			if githubOutput {
				if err := writeToGithubOutput("item-id", []byte(result.ItemID)); err != nil {
					return err
				}
			}

			return nil
		},
	}
	cmd.Flags().StringVar(&req.BoardID, "board-id", "", "Monday.com id for the board we're modifying")
	cmd.Flags().StringVar(&req.ItemID, "item-id", "", "Item id for the item within the board we're updating")
	cmd.Flags().StringVar(&req.ColumnID, "column-id", "", "The column within the item upon which we're making the update")
	cmd.Flags().StringVar(&req.Value, "value", "", "The actual value that the column will take on after update")
	cmd.Flags().StringVar(&req.ColumnValues, "column-values", "", "JSON object of column ids to values, sent as change_multiple_column_values")

	_ = cmd.MarkFlagRequired("board-id")
	_ = cmd.MarkFlagRequired("item-id")
	cmd.MarkFlagsRequiredTogether("column-id", "value")
	cmd.MarkFlagsOneRequired("column-id", "column-values")
	cmd.MarkFlagsMutuallyExclusive("column-values", "column-id")
	cmd.MarkFlagsMutuallyExclusive("column-values", "value")
	cmd.Flags().BoolVar(&githubOutput, "github-output", false, "Write updated item's item-id to $GITHUB_OUTPUT")

	return cmd
}
