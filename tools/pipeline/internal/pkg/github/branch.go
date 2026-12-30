// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"context"
	"errors"
	"log/slog"

	libgithub "github.com/google/go-github/v83/github"
	slogctx "github.com/veqryn/slog-context"
)

// deleteBranch deletes the given branch. If the branch does not exist the error
// is ignored.
func deleteBranch(ctx context.Context, github *libgithub.Client, owner, repo, branch string) error {
	ctx = slogctx.Append(ctx, slog.String("owner", owner), slog.String("repo", repo), slog.String("branch", branch))
	slog.Default().DebugContext(ctx, "deleting branch")

	_, err := github.Git.DeleteRef(ctx, owner, repo, "heads/"+branch)

	// GitHub also returns a 422 for protected branches and other rule
	// violations, so we check the message rather than the status code.
	var ghErr *libgithub.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Message == "Reference does not exist" {
		return nil
	}

	return err
}
