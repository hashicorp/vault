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

// TestUpdateItemReq_Run verifies UpdateItemReq.Run against a minimal httptest
// server standing in for Monday.com. It asserts the exact mutation and
// variables sent on the wire, that the response is mapped into UpdateItemRes
// (with the requested value echoed as NewValue), and that non-retryable GraphQL
// errors (HTTP 200 with an errors array, including a nonexistent status label
// reported as ColumnValueException/missingLabel) are surfaced after one request.
// Generic retry behavior is covered in retry_test.go.
func TestUpdateItemReq_Run(t *testing.T) {
	t.Parallel()

	const (
		// The mutation that Run() should be sending
		updateItemMutation = `mutation ($boardId:ID!$columnId:String!$itemId:ID!$value:String!){change_simple_column_value(board_id: $boardId, item_id: $itemId, column_id: $columnId, value: $value){id,name}}`

		// Response bodies captured from the Monday.com API on a
		// throwaway board. IDs and request IDs were replaced with fake values.
		successResponse  = `{"data":{"change_simple_column_value":{"id":"2222222222","name":"Item 1"}},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		missingLabelResp = `{"errors":[{"message":"This status label doesn't exist, possible statuses are: {0: Working on it, 1: Done, 2: Stuck}","locations":[{"line":1,"column":54}],"path":["change_simple_column_value"],"extensions":{"code":"ColumnValueException","status_code":200,"error_data":{"column_type":"color","column_id":"status","column_value":"{\"label\" => \"NoSuchLabel\"}","column_validation_error_code":"missingLabel","column_name":"Status"}}}],"data":{"change_simple_column_value":null},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		itemNotFoundResp = `{"errors":[{"message":"Item not found","locations":[{"line":1,"column":54}],"path":["change_simple_column_value"],"extensions":{"code":"InvalidItemIdException","status_code":200,"error_data":{"item_id":999999999999}}}],"data":{"change_simple_column_value":null},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`

		updateItemErrorPrefix = "change_simple_column_value mutation"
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

	// run executes req against an httptest server that answers each request
	// with the next reply (the last reply repeats), and returns the result
	// along with every request the server saw.
	run := func(t *testing.T, req *UpdateItemReq, replies []serverReply) (*UpdateItemRes, []wireRequest, error) {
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

	updateReq := &UpdateItemReq{
		BoardID:    "1111111111",
		ItemID:     "2222222222",
		ColumnID:   "status",
		Value:      "Done",
		retryDelay: time.Millisecond,
	}
	updateVars := map[string]any{
		"boardId":  "1111111111",
		"itemId":   "2222222222",
		"columnId": "status",
		"value":    "Done",
	}
	updateRes := &UpdateItemRes{ItemID: "2222222222", ItemName: "Item 1", NewValue: "Done"}

	for name, tc := range map[string]struct {
		req       *UpdateItemReq
		replies   []serverReply // the last reply repeats
		wantCalls int
		wantRes   *UpdateItemRes
		wantErr   string
	}{
		"success: response mapped into result": {
			req: updateReq, replies: []serverReply{ok}, wantCalls: 1, wantRes: updateRes,
		},
		"no retry: GraphQL missing status label in 200 response": {
			req: updateReq, replies: []serverReply{{status: 200, body: missingLabelResp}}, wantCalls: 1,
			wantErr: "This status label doesn't exist",
		},
		"no retry: GraphQL item not found in 200 response": {
			req: updateReq, replies: []serverReply{{status: 200, body: itemNotFoundResp}}, wantCalls: 1,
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
				require.Equal(t, updateItemMutation, r.Query)
				require.Equal(t, updateVars, r.Variables)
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
