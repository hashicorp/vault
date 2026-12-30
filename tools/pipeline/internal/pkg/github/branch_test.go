// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"net/http"
	"testing"

	"github.com/hashicorp/vault/tools/pipeline/internal/pkg/github/githubtest"
	"github.com/stretchr/testify/require"
)

func Test_deleteBranch(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		status    int
		body      string
		expectErr string
	}{
		"deletes": {
			status: http.StatusNoContent,
		},
		"branch does not exist": {
			status: http.StatusUnprocessableEntity,
			body:   `{"message":"Reference does not exist"}`,
		},
		"rejected by a branch rule": {
			status:    http.StatusUnprocessableEntity,
			body:      `{"message":"Cannot delete this branch"}`,
			expectErr: "Cannot delete this branch",
		},
		"forbidden": {
			status:    http.StatusForbidden,
			body:      `{"message":"Resource not accessible"}`,
			expectErr: "Resource not accessible",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client, mux, teardown := githubtest.SetupTestClient(t)
			t.Cleanup(teardown)

			mux.HandleFunc("DELETE /repos/hashicorp/vault/git/refs/heads/feature/x", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			})

			err := deleteBranch(t.Context(), client, "hashicorp", "vault", "feature/x")
			if test.expectErr != "" {
				require.ErrorContains(t, err, test.expectErr)
				return
			}
			require.NoError(t, err)
		})
	}
}
