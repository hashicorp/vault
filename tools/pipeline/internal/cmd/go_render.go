// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import "github.com/spf13/cobra"

func newGoRenderCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "render", Short: "Render Go reports"}
	cmd.AddCommand(newGoRenderFailureDetailsCmd())
	return cmd
}
