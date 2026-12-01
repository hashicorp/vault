// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

// Package monday provides a client for the Monday.com GraphQL API.
//
// # Retry policy
//
// Every API call goes through Client.Query or Client.Mutate (client.go),
// which require one of two retry policies. Choose the policy by the call's
// side effects: would repeating it after a lost response change state twice?
// Delays and attempt counts are shared by both.
//
//   - idempotentPolicy: queries, including standalone ones such as
//     get-item-id, get-board and list-items, and the idempotent writes
//     update, delete and archive. Retries 429, 5xx and complexity errors.
//   - createPolicy: create-item, create-subitem, create-board and
//     duplicate-board. Retries only 429 and complexity errors, because a 5xx
//     after a committed create would produce a duplicate.
//
// No policy retries 400, 401, 403 or other GraphQL errors. Retry lives in a
// helper rather than an http.RoundTripper because complexity errors arrive as
// GraphQL errors in an HTTP 200 response. Policies are tested once in
// retry_test.go and client_test.go, which also fails if code in this package
// reaches the API without going through Client.
//
// # Testing
//
// Per-command tests cover flags, valid and invalid values, not found and
// output shape. Protocol behavior such as retry on 503 or no retry on 401 is
// tested once in retry_test.go and client_test.go, so do not repeat those rows
// per command. Keep a row only when it guards a command-specific policy, for
// example that a create command does not retry on 503.
package monday
