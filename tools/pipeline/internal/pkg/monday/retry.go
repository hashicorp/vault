// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"time"

	"github.com/avast/retry-go/v4"
)

// maxAttempts is the total number of attempts, including the first.
const maxAttempts = 5

// defaultRetryDelay is the fixed delay between attempts when a request fails
// with a retryable error.
const defaultRetryDelay = 5 * time.Second

// retryDelayOrDefault returns d, or defaultRetryDelay when d is zero. The
// Client carries an unexported delay override so tests can shorten the wait.
func retryDelayOrDefault(d time.Duration) time.Duration {
	if d == 0 {
		return defaultRetryDelay
	}
	return d
}

// retryPolicy reports whether an error from a Monday.com request is safe to
// retry. Every call to the API passes one of the policies below to
// Client.Query or Client.Mutate, chosen by the call's side effects.
//
// Retry is applied at this layer, not in an http.RoundTripper, because
// complexity-budget errors arrive as GraphQL errors in an HTTP 200 response
// and are invisible to a transport.
type retryPolicy func(err error) bool

var (
	// idempotentPolicy is for queries and for mutations that converge on the
	// same state when repeated (update, delete, archive). It retries 429, 5xx
	// and complexity errors, and never 400/401/403. Monday.com accepts a
	// repeated delete_item or archive_board, but a repeated delete_board
	// returns 403, so a hard delete retried after a lost response can report
	// that error even though the board is gone.
	idempotentPolicy retryPolicy = isRetryableError

	// createPolicy is for mutations that create objects. They have no
	// idempotency key, so a 5xx after the server committed would create a
	// duplicate. Only 429 and complexity errors, which are rejected before
	// execution, are retried.
	createPolicy retryPolicy = isCreateRetryableError
)

// doWithRetry runs fn up to maxAttempts times with a fixed delay, retrying
// only errors accepted by policy. A zero delay uses defaultRetryDelay.
func doWithRetry(ctx context.Context, policy retryPolicy, delay time.Duration, fn func() error) error {
	return retry.Do(
		fn,
		retry.Attempts(maxAttempts),
		retry.Delay(retryDelayOrDefault(delay)),
		retry.DelayType(retry.FixedDelay),
		retry.Context(ctx),
		retry.RetryIf(retry.RetryIfFunc(policy)),
		retry.WrapContextErrorWithLastError(true),
	)
}
