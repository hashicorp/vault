// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"errors"
	"os"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/github"
	"github.com/spf13/cobra"
)

func newGithubResolveFailureDetailsCmd(state *githubCommandState) *cobra.Command {
	req := &github.ResolveFailureDetailsReq{}
	cmd := &cobra.Command{
		Use:   "failure-details",
		Short: "Link existing failure summaries to verified job-log diagnostics",
		Long: `Resolve manifests from pipeline go render failure-details after jobs finish.
Only update matching rows after verifying the current run, attempt, step,
unique markers and diagnostic fingerprints. Leave original job links on errors.
Reporting workflows must keep this command non-blocking.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if err := validateFailureFormat(cmd); err != nil {
				return err
			}
			req.Owner, req.Repo = state.Owner, state.Repo
			req.ServerURL = "https://" + state.GithubHost
			res, runErr := req.Run(cmd.Context(), state.GithubV3)
			if res == nil {
				return runErr
			}
			return errors.Join(runErr, printFailureResult(cmd, res, false))
		},
	}
	cmd.Flags().StringVar(&req.Manifests, "manifests", "", "Directory of failure-details manifests")
	cmd.Flags().StringVar(&req.Summaries, "summaries", "", "Directory of existing failure summaries")
	cmd.Flags().StringVar(&req.RunID, "run-id", os.Getenv("GITHUB_RUN_ID"), "Current workflow run ID")
	cmd.Flags().StringVar(&req.Attempt, "run-attempt", os.Getenv("GITHUB_RUN_ATTEMPT"), "Current workflow run attempt")
	return cmd
}
