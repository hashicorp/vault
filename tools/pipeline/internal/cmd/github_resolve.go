// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import "github.com/spf13/cobra"

func newGithubResolveCmd(state *githubCommandState) *cobra.Command {
	cmd := &cobra.Command{Use: "resolve", Short: "Resolve GitHub report references"}
	cmd.AddCommand(newGithubResolveFailureDetailsCmd(state))
	return cmd
}
