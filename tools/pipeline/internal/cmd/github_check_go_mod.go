// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package cmd

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/github"
	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/golang"
	"github.com/spf13/cobra"
)

var checkGithubGoModReq = github.CheckGoModDiffReq{
	DiffOpts: golang.DefaultDiffOpts(),
	Paths:    []string{},
}

var (
	checkGoModCommentOwner string
	checkGoModCommentRepo  string
	checkGoModCommentPR    int
)

func newGithubCheckGoModDiffCmd() *cobra.Command {
	checkGoModCmd := &cobra.Command{
		Use:   "go-mod-diff [FLAGS]",
		Short: "Compare Go modules for equality",
		Long:  "Compare one-or-more Go modules from different branches hosted in Github",
		RunE:  runCheckGithubGoModCmd,
	}

	// Repository, branch, and path flags
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.AOwner, "a-owner", "hashicorp", "The Github organization hosting the a branch")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.ARepo, "a-repo", "vault-enterprise", "The Github repository hosting the a branch")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.ABranch, "a-branch", "", "The name of the a branch we want diff")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.BOwner, "b-owner", "hashicorp", "The Github organization hosting the b branch")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.BRepo, "b-repo", "vault-enterprise", "The Github repository hosting the b branch")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.BBranch, "b-branch", "", "The name of the b branch we want diff")
	checkGoModCmd.PersistentFlags().StringSliceVarP(&checkGithubGoModReq.Paths, "path", "p", []string{}, "The go.mod paths relative to the repository to use. e.g. -p go.mod -p api/go.mod")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.WorkspaceModules, "workspace-modules", false, "Compare the go.mod of every module in the local go.work instead of --path. The go.work must be in the repository root")
	checkGoModCmd.PersistentFlags().StringVar(&checkGithubGoModReq.GoWork, "go-work", "", "Path to go.work for --workspace-modules. Defaults to the first go.work in the current directory or its parents")

	checkGoModCmd.PersistentFlags().StringVar(&checkGoModCommentOwner, "comment-owner", "hashicorp", "The Github organization hosting the pull request to comment the drift on")
	checkGoModCmd.PersistentFlags().StringVar(&checkGoModCommentRepo, "comment-repo", "vault-enterprise", "The Github repository hosting the pull request to comment the drift on")
	checkGoModCmd.PersistentFlags().IntVar(&checkGoModCommentPR, "comment-pr", 0, "The pull request number to comment the drift on as markdown. A failure to comment does not fail the check")

	err := checkGoModCmd.MarkPersistentFlagRequired("a-branch")
	if err != nil {
		panic(err)
	}
	err = checkGoModCmd.MarkPersistentFlagRequired("b-branch")
	if err != nil {
		panic(err)
	}

	// Diff option flags
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.ParseLax, "lax", false, "Parse the modules in lax mode to ignore newer and unknown directives")

	// Enable or disable diffing at a directive level
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Module, "module", true, "Compare the module directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Go, "go", true, "Compare the go directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Toolchain, "toolchain", true, "Compare the toolchain directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Godebug, "godebug", true, "Compare the godebug directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Require, "require", true, "Compare the require directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Replace, "replace", true, "Compare the replace directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Retract, "retract", true, "Compare the retract directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Tool, "tool", true, "Compare the tool directives in both files")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.Ignore, "ignore", true, "Compare the ignore directives in both files")

	// Enable or disable strict diffing at a directive level. When strict diffing is disabled only like directives will be compared.
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.StrictDiffRequire, "strict-require", true, "Strictly compare the requires directives in both files. When true all requires are compared, otherwise only shared requires are compared")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.StrictDiffExclude, "strict-exclude", true, "Strictly compare the excludes directives in both files. When true all excludes are compared, otherwise only shared excludes are compared")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.StrictDiffReplace, "strict-replace", true, "Strictly compare the replace directives in both files. When true all replaces are compared, otherwise only shared replaces are compared")
	checkGoModCmd.PersistentFlags().BoolVar(&checkGithubGoModReq.DiffOpts.StrictDiffRetract, "strict-retract", true, "Strictly compare the retract directives in both files. When true all retracts are compared, otherwise only shared retract directives are compared")

	// Explicitly exclude individual directives. Can use literal directive values or path style globs.
	checkGoModCmd.PersistentFlags().StringArrayVar(&checkGithubGoModReq.DiffOpts.ExcludeRequire, "exclude-require", nil, "repeatable glob/literal pattern; skip matching module paths in require directives")
	checkGoModCmd.PersistentFlags().StringArrayVar(&checkGithubGoModReq.DiffOpts.ExcludeReplace, "exclude-replace", nil, "repeatable glob/literal pattern; skip matching module paths in replace directives (old or new path)")
	checkGoModCmd.PersistentFlags().StringArrayVar(&checkGithubGoModReq.AllowRequire, "allow-require", nil, "repeatable module-path:a-version:b-version; allow a require drift only when the A and B versions both match. e.g. github.com/hashicorp/vault-plugin-secrets-azure:v0.23.0:v0.25.0")

	return checkGoModCmd
}

func runCheckGithubGoModCmd(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true // Don't spam the usage on failure

	res, err := checkGithubGoModReq.Run(cmd.Context(), githubCmdState.GithubV3, rootCfg.git)
	if err != nil {
		return err
	}

	switch rootCfg.format {
	case "json":
		b, err1 := res.ToJSON()
		if err1 != nil {
			err = errors.Join(err, err1)
		} else {
			fmt.Println(string(b))
		}
	case "markdown":
		tbl, err1 := res.ToMarkdownTable(err)
		if err1 != nil {
			err = errors.Join(err, err1)
		} else {
			tbl.SetTitle("Go Mod Diff")
			fmt.Println(tbl.RenderMarkdown())
		}
	default:
		tbl, err1 := res.ToTable(err)
		if err1 != nil {
			err = errors.Join(err, err1)
		} else {
			if text := tbl.Render(); text != "" {
				fmt.Println(text)
			}
		}
	}

	// Commenting is best effort and must never change the result of the check.
	if checkGoModCommentPR > 0 {
		cerr := res.CommentOnPullRequest(
			cmd.Context(), githubCmdState.GithubV3,
			checkGoModCommentOwner, checkGoModCommentRepo, checkGoModCommentPR, err,
		)
		if cerr != nil {
			slog.Default().WarnContext(cmd.Context(), "unable to comment go.mod diff on pull request", "error", cerr)
		}
	}

	return errors.Join(err, res.Err())
}
