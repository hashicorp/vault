// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// TestGoRenderFailureDetailsCmd verifies flags, output formats and the literal
// workflow-command guard without mutating stdout or making network requests.
func TestGoRenderFailureDetailsCmd(t *testing.T) {
	// Environment defaults and GITHUB_OUTPUT are process-wide; keep this sequential.
	t.Setenv("GITHUB_ACTIONS", "false")
	for name, tc := range map[string]struct {
		args          []string
		wantErr       string
		passing       bool
		githubActions bool
	}{
		"table":          {},
		"json":           {args: []string{"--format", "json"}},
		"json in CI":     {args: []string{"--format", "json"}, githubActions: true},
		"workflow":       {args: []string{"--github-output"}},
		"workflow in CI": {args: []string{"--github-output"}, githubActions: true},
		"conflicting output": {
			args: []string{"--github-output", "--format", "json"}, wantErr: "--github-output requires --format table",
		},
		"conflicting output in CI": {
			args: []string{"--github-output", "--format", "json"}, wantErr: "--github-output requires --format table",
			githubActions: true,
		},
		"passing":      {args: []string{"--github-output"}, passing: true},
		"bad format":   {args: []string{"--format", "csv"}, wantErr: "unsupported format"},
		"extra args":   {args: []string{"unexpected"}, wantErr: "unknown command"},
		"unknown flag": {args: []string{"--unknown"}, wantErr: "unknown flag"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.githubActions {
				t.Setenv("GITHUB_ACTIONS", "true")
			}
			dir := t.TempDir()
			outputPath := filepath.Join(dir, "output")
			t.Setenv("GITHUB_OUTPUT", outputPath)
			summary := filepath.Join(dir, "failure-summary-test.md")
			events := filepath.Join(dir, "events.jsonl")
			manifest := filepath.Join(dir, "failure-details-test.json")
			row := "| standard | pkg | TestA | 0.1 | 1 | [view test results](https://github.com/o/r/actions/runs/123/job/456) |\n"
			if tc.passing {
				row = ""
			}
			require.NoError(t, os.WriteFile(summary, []byte(row), 0o600))
			require.NoError(t, os.WriteFile(events, []byte(
				"{\"Package\":\"pkg\",\"Test\":\"TestA\",\"Action\":\"run\"}\n"+
					"{\"Package\":\"pkg\",\"Test\":\"TestA\",\"Action\":\"output\",\"Output\":\"file.go:1: expected 1, got 4\\n::error::untrusted | `text`\\r\\n::set-output name=bad::value\\n##[error]legacy text\\n\\u2028::warning::text\"}\n"+
					"{\"Package\":\"pkg\",\"Test\":\"TestA\",\"Action\":\"fail\"}\n"), 0o600))
			parent := &cobra.Command{Use: "go"}
			parent.PersistentFlags().StringP("format", "f", "table", "")
			parent.AddCommand(newGoRenderCmd())
			var output bytes.Buffer
			parent.SetOut(&output)
			parent.SetErr(io.Discard)
			args := []string{
				"render", "failure-details", "--summary", summary, "--events", events,
				"--manifest", manifest, "--run-id", "123", "--run-attempt", "1",
				"--job-url", "https://github.com/o/r/actions/runs/123/job/456",
			}
			parent.SetArgs(append(args, tc.args...))
			err := parent.Execute()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NoFileExists(t, manifest)
				require.NoFileExists(t, outputPath)
				return
			}
			require.NoError(t, err)
			switch name {
			case "json", "json in CI":
				require.True(t, json.Valid(output.Bytes()))
				require.Len(t, strings.Split(strings.TrimSpace(output.String()), "\n"), 1)
				require.NotContains(t, output.String(), "::stop-commands::")
				require.NotContains(t, output.String(), "::")
				require.NotContains(t, output.String(), "##[")
				var result struct{ Report string }
				require.NoError(t, json.Unmarshal(output.Bytes(), &result))
				require.Contains(t, result.Report, "::error::untrusted")
				require.Contains(t, result.Report, "::set-output name=bad::value")
				require.Contains(t, result.Report, "##[error]legacy text")
				require.NoFileExists(t, outputPath)
			case "workflow", "workflow in CI":
				lines := strings.Split(strings.TrimSpace(output.String()), "\n")
				require.True(t, strings.HasPrefix(lines[0], "::stop-commands::"))
				token := strings.TrimPrefix(lines[0], "::stop-commands::")
				require.Equal(t, "::"+token+"::", lines[len(lines)-1])
				require.Contains(t, output.String(), "  ::error::untrusted | `text`")
				data, err := os.ReadFile(outputPath)
				require.NoError(t, err)
				require.Equal(t, "has-details=true\n", string(data))
			case "passing":
				require.Contains(t, output.String(), "unchanged")
				require.NoFileExists(t, manifest)
				require.NoFileExists(t, outputPath)
			default:
				require.Contains(t, output.String(), "expected 1, got 4")
			}
		})
	}
}

// TestFailureDetailsCmd_Registration ensures both commands are discoverable and
// preserve inherited repository flags without conflicting with existing commands.
func TestFailureDetailsCmd_Registration(t *testing.T) {
	goParent := newGoCmd()
	render, _, err := goParent.Find([]string{"render", "failure-details"})
	require.NoError(t, err)
	require.Equal(t, "failure-details", render.Name())
	parent := newGithubCmd()
	resolve, _, err := parent.Find([]string{"resolve", "failure-details"})
	require.NoError(t, err)
	require.Equal(t, "failure-details", resolve.Name())
	require.NotPanics(t, func() { resolve.InheritedFlags() })
	require.Equal(t, "hashicorp", resolve.InheritedFlags().Lookup("owner").DefValue)
	require.Equal(t, "vault-enterprise", resolve.InheritedFlags().Lookup("repo").DefValue)
}

// TestGithubResolveFailureDetailsCmd verifies format rejection and empty artifact
// handling without relying on credentials or a live GitHub repository.
func TestGithubResolveFailureDetailsCmd(t *testing.T) {
	for _, actions := range []string{"false", "true"} {
		t.Run("GITHUB_ACTIONS="+actions, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", actions)
			for _, format := range []string{"table", "json", "csv"} {
				t.Run(format, func(t *testing.T) {
					state := &githubCommandState{Owner: "owner", Repo: "repo", GithubHost: "github.com", GithubV3: githubCmdState.GithubV3}
					parent := &cobra.Command{Use: "github"}
					parent.PersistentFlags().String("format", format, "")
					parent.AddCommand(newGithubResolveCmd(state))
					var output bytes.Buffer
					parent.SetOut(&output)
					parent.SetErr(io.Discard)
					dir := t.TempDir()
					parent.SetArgs([]string{
						"resolve", "failure-details", "--run-id", "123",
						"--run-attempt", "1", "--manifests", dir, "--summaries", dir,
					})
					err := parent.Execute()
					if format == "csv" {
						require.ErrorContains(t, err, "unsupported format")
						return
					}
					require.NoError(t, err)
					if format == "json" {
						require.JSONEq(t, `{"artifacts":[]}`, output.String())
						require.NotContains(t, output.String(), "::stop-commands::")
					} else {
						require.Contains(t, output.String(), "keeping existing job links")
					}
				})
			}
		})
	}
}
