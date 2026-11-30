// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/stretchr/testify/require"
)

// TestCreateSubitemReq_Run verifies CreateSubitemReq.Run against a minimal
// httptest server standing in for Monday.com. It asserts the exact mutation
// and variables sent on the wire (ID!, String! and JSON! variable types, with
// column_values always an empty JSON object), that the response is mapped into
// CreateSubitemRes, that a 503 is not retried (creates are not idempotent), and
// that non-retryable GraphQL errors (HTTP 200 with an errors array, such as a
// missing parent item) are surfaced after one request. Generic retry behavior
// is covered in retry_test.go.
func TestCreateSubitemReq_Run(t *testing.T) {
	t.Parallel()

	const (
		// The mutation that Run() should be sending
		createSubitemMutation = `mutation ($columnValues:JSON!$itemName:String!$parentItemId:ID!){create_subitem(parent_item_id: $parentItemId, item_name: $itemName, column_values: $columnValues){id}}`

		// Response bodies captured from the Monday.com API on a
		// throwaway board, except complexityResponse, which is a placeholder.
		// IDs and request IDs were replaced with fake values.
		successResponse      = `{"data":{"create_subitem":{"id":"3333333333"}},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		unauthorizedResponse = `{"errors":["Not Authenticated"]}`
		itemNotFoundResp     = `{"errors":[{"message":"Item not found","locations":[{"line":1,"column":43}],"path":["create_subitem"],"extensions":{"code":"InvalidItemIdException","status_code":200,"error_data":{"item_id":null}}}],"data":{"create_subitem":null},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		complexityResponse   = `{"errors":[{"message":"Complexity budget exhausted, retry after 10 seconds"}]}`

		createSubitemErrorPrefix = "create_subitem mutation"
	)

	// wireRequest is the GraphQL request body that Run() sends to the server.
	type wireRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}

	// serverReply is one canned response from the fake Monday.com server.
	type serverReply struct {
		status int
		body   string
	}

	ok := serverReply{status: 200, body: successResponse}
	httpErr := func(status int) serverReply { return serverReply{status: status, body: `{}`} }

	// run executes req against an httptest server that answers each request
	// with the next reply (the last reply repeats), and returns the result
	// along with every request the server saw.
	run := func(t *testing.T, req *CreateSubitemReq, replies []serverReply) (*CreateSubitemRes, []wireRequest, error) {
		t.Helper()
		var mu sync.Mutex
		var reqs []wireRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got wireRequest
			_ = json.NewDecoder(r.Body).Decode(&got)
			mu.Lock()
			reqs = append(reqs, got)
			n := len(reqs)
			mu.Unlock()

			rep := replies[min(n-1, len(replies)-1)]
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rep.status)
			_, _ = w.Write([]byte(rep.body))
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())

		res, err := req.Run(context.Background(), c)
		mu.Lock()
		defer mu.Unlock()
		return res, append([]wireRequest(nil), reqs...), err
	}

	subitemReq := &CreateSubitemReq{
		ParentItemID: "1210003",
		ItemName:     "Release Checklist",
		retryDelay:   time.Millisecond,
	}
	subitemVars := map[string]any{
		"parentItemId": "1210003",
		"itemName":     "Release Checklist",
		"columnValues": "{}",
	}
	subitemRes := &CreateSubitemRes{SubitemID: "3333333333"}

	// A status is sent in the same call as column_values, as a label on the
	// "status" column. The mutation text is unchanged because create_subitem
	// already declares column_values.
	for name, tc := range map[string]struct {
		status     string
		wantValues string
	}{
		"status: label is sent as column_values": {status: "Not started", wantValues: `{"status":{"label":"Not started"}}`},
		"status: label case is preserved":        {status: "Not Started", wantValues: `{"status":{"label":"Not Started"}}`},
		"status: quotes in label are escaped":    {status: `Say "hi"`, wantValues: `{"status":{"label":"Say \"hi\""}}`},
		"status: backslash in label is escaped":  {status: `a\b`, wantValues: `{"status":{"label":"a\\b"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := &CreateSubitemReq{ParentItemID: "1210003", ItemName: "Release Checklist", Status: tc.status, retryDelay: time.Millisecond}
			res, reqs, err := run(t, req, []serverReply{ok})
			require.NoError(t, err)
			require.Equal(t, subitemRes, res)
			require.Len(t, reqs, 1, "expected a single call")
			require.Equal(t, createSubitemMutation, reqs[0].Query)
			require.Equal(t, map[string]any{
				"parentItemId": "1210003",
				"itemName":     "Release Checklist",
				"columnValues": tc.wantValues,
			}, reqs[0].Variables)
		})
	}

	// Every retry attempt must carry the same status.
	t.Run("status: retried attempts keep the status", func(t *testing.T) {
		t.Parallel()

		req := &CreateSubitemReq{ParentItemID: "1210003", ItemName: "Release Checklist", Status: "Not started", retryDelay: time.Millisecond}
		res, reqs, err := run(t, req, []serverReply{httpErr(429), httpErr(429), ok})
		require.NoError(t, err)
		require.Equal(t, subitemRes, res)
		require.Len(t, reqs, 3)
		for _, r := range reqs {
			require.Equal(t, `{"status":{"label":"Not started"}}`, r.Variables["columnValues"])
		}
	})

	// Monday.com rejects an unknown or wrong-case label with a GraphQL error
	// (for example missingLabel). Retrying cannot fix it, so it must surface
	// after a single attempt.
	t.Run("status: rejected label fails immediately without retrying", func(t *testing.T) {
		t.Parallel()

		missingLabel := serverReply{status: 200, body: `{"errors":[{"message":"missingLabel","extensions":{"code":"ColumnValueException"}}],"data":{"create_subitem":null}}`}
		req := &CreateSubitemReq{ParentItemID: "1210003", ItemName: "Release Checklist", Status: "not started", retryDelay: time.Millisecond}
		res, reqs, err := run(t, req, []serverReply{missingLabel})
		require.Nil(t, res)
		require.ErrorContains(t, err, createSubitemErrorPrefix)
		require.ErrorContains(t, err, "missingLabel")
		require.Len(t, reqs, 1)
	})

	for name, tc := range map[string]struct {
		req       *CreateSubitemReq
		replies   []serverReply // the last reply repeats
		wantCalls int
		wantRes   *CreateSubitemRes
		wantErr   string
	}{
		"success: response mapped into result": {
			req: subitemReq, replies: []serverReply{ok}, wantCalls: 1, wantRes: subitemRes,
		},
		// Creates have no idempotency key, so a 5xx after a committed create
		// would make a duplicate. Only 429 and complexity errors are retried.
		"no retry: HTTP 503 (create is not idempotent)": {
			req: subitemReq, replies: []serverReply{httpErr(503)}, wantCalls: 1, wantErr: createSubitemErrorPrefix,
		},
		"no retry: GraphQL item not found in 200 response": {
			req: subitemReq, replies: []serverReply{{status: 200, body: itemNotFoundResp}}, wantCalls: 1,
			wantErr: "Item not found",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, reqs, err := run(t, tc.req, tc.replies)

			// Make sure retryable errors are retried and everything else is sent once
			require.Len(t, reqs, tc.wantCalls, "unexpected number of requests")
			// Make sure every attempt sends the correct mutation and variables
			for _, r := range reqs {
				require.Equal(t, createSubitemMutation, r.Query)
				require.Equal(t, subitemVars, r.Variables)
			}

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			// Make sure the response is mapped into the result
			require.Equal(t, tc.wantRes, res)
		})
	}
}
