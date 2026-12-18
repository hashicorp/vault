// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/github"
	"github.com/spf13/cobra"
)

func newGoRenderFailureDetailsCmd() *cobra.Command {
	req := &github.RenderFailureDetailsReq{}
	var githubOutput bool
	cmd := &cobra.Command{
		Use:   "failure-details",
		Short: "Render bounded diagnostics for final Go test failures",
		Long: `Read the existing failure-summary rows and full gotestsum JSON events.
Preserve the latest attempt, print bounded assertion/panic/timeout diagnostics,
and write metadata for pipeline github resolve failure-details.
Package-only timeouts are labeled without guessing the failing test name.
Reports contain at most 10 failures, 15 lines per failure and 400 bytes per line.
Unreported rows keep their job links. Package timeouts are a fallback only when
the summary contains no named failures for that package.
Unmarked output keeps its job link if it exceeds the line limit or contains
multiple source locations, since plain errors and cleanup logs look alike.
JSON output is machine-readable, including in GitHub Actions.
Use --github-output in the Failure details step to enable its metadata upload.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			if err := validateFailureFormat(cmd); err != nil {
				return err
			}
			format, err := cmd.Flags().GetString("format")
			if err != nil {
				return err
			}
			if githubOutput && format != "table" {
				return errors.New("--github-output requires --format table for linkable log output")
			}
			res, err := req.Run(cmd.Context())
			if err != nil {
				return err
			}
			if err := printFailureResult(cmd, res, githubOutput); err != nil {
				return err
			}
			if githubOutput && res.Reported > 0 {
				return writeToGithubOutput("has-details", []byte("true"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&req.Summary, "summary", "", "Existing six-column failure summary")
	cmd.Flags().StringVar(&req.Events, "events", "", "Full gotestsum JSON event file")
	cmd.Flags().StringVar(&req.Manifest, "manifest", "", "Output failure-details manifest")
	cmd.Flags().StringVar(&req.RunID, "run-id", os.Getenv("GITHUB_RUN_ID"), "Source workflow run ID")
	cmd.Flags().StringVar(&req.Attempt, "run-attempt", os.Getenv("GITHUB_RUN_ATTEMPT"), "Source workflow run attempt")
	cmd.Flags().StringVar(&req.JobURL, "job-url", os.Getenv("GH_JOB_URL"), "Source job URL")
	cmd.Flags().BoolVar(&githubOutput, "github-output", false, "Write has-details to GITHUB_OUTPUT and emit literal log text (requires --format table)")
	return cmd
}

func validateFailureFormat(cmd *cobra.Command) error {
	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return err
	}
	if format != "json" && format != "table" {
		return fmt.Errorf("unsupported format: %s (expected table or json)", format)
	}
	return nil
}

type failureDetailsResult interface {
	ToJSON() ([]byte, error)
	ToTable() string
}

func printFailureResult(cmd *cobra.Command, res failureDetailsResult, literal bool) (err error) {
	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return err
	}
	if format == "json" {
		data, jsonErr := res.ToJSON()
		if jsonErr != nil {
			return jsonErr
		}
		// Escape runner-command prefixes inside JSON strings without adding
		// non-JSON wrappers. Decoding still returns the original string values.
		output := strings.NewReplacer("::", `\u003a\u003a`, "##[", `\u0023\u0023[`).Replace(string(data))
		_, err = fmt.Fprintln(cmd.OutOrStdout(), output)
		return err
	}
	output := res.ToTable()
	writer := cmd.OutOrStdout()
	if literal || os.Getenv("GITHUB_ACTIONS") == "true" {
		// Treat diagnostics as text, never as runner commands or annotations.
		token := rand.Text()
		if _, err := fmt.Fprintf(writer, "::stop-commands::%s\n", token); err != nil {
			return err
		}
		defer func() {
			_, restoreErr := fmt.Fprintf(writer, "::%s::\n", token)
			err = errors.Join(err, restoreErr)
		}()
	}
	_, err = io.WriteString(writer, output+"\n")
	return err
}
