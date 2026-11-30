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

// TestDuplicateBoardReq_Run verifies DuplicateBoardReq.Run against a minimal
// httptest server standing in for Monday.com. It asserts the exact mutation
// and variables sent on the wire (including the DuplicateBoardType enum type
// and the default duplicate type), that the nested board in the response is
// mapped into DuplicateBoardRes, that a 503 is not retried (duplicating is not
// idempotent), and that non-retryable GraphQL errors (HTTP 200 with an errors
// array) are surfaced after one request. Generic retry behavior is covered in
// retry_test.go.
func TestDuplicateBoardReq_Run(t *testing.T) {
	t.Parallel()

	const (
		// The mutation that Run() should be sending
		duplicateBoardMutation = `mutation ($boardId:ID!$boardName:String!$dupType:DuplicateBoardType!){duplicate_board(board_id: $boardId, duplicate_type: $dupType, board_name: $boardName){board{id,name}}}`

		// Response bodies captured from the Monday.com API on a
		// throwaway board, except complexityResponse, which is a placeholder.
		// IDs and request IDs were replaced with fake values.
		successResponse      = `{"data":{"duplicate_board":{"board":{"id":"4444444444","name":"vault-51558 copy"}}},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		unauthorizedResponse = `{"errors":["Not Authenticated"]}`
		boardNotFoundResp    = `{"errors":[{"message":"Board not found","locations":[{"line":1,"column":57}],"path":["duplicate_board"],"extensions":{"code":"ResourceNotFoundException","status_code":404,"error_data":{"resource_type":"board","board_id":999999999999,"error_reason":"store.monday.automation.error.missing_board"}}}],"data":{"duplicate_board":null},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		complexityResponse   = `{"errors":[{"message":"Complexity budget exhausted, retry after 10 seconds"}]}`

		duplicateBoardErrorPrefix = "duplicate_board mutation"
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
	run := func(t *testing.T, req *DuplicateBoardReq, replies []serverReply) (*DuplicateBoardRes, []wireRequest, error) {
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

	dupReq := func(dupType DuplicateBoardType) *DuplicateBoardReq {
		return &DuplicateBoardReq{
			TemplateID:    "1111111111",
			BoardName:     "vault-51558 copy",
			DuplicateType: dupType,
			retryDelay:    time.Millisecond,
		}
	}
	dupVars := func(dupType string) map[string]any {
		return map[string]any{"boardId": "1111111111", "dupType": dupType, "boardName": "vault-51558 copy"}
	}
	structureVars := dupVars("duplicate_board_with_structure")
	dupRes := &DuplicateBoardRes{BoardID: "4444444444", BoardName: "vault-51558 copy"}

	for name, tc := range map[string]struct {
		req       *DuplicateBoardReq
		replies   []serverReply // the last reply repeats
		wantCalls int
		wantVars  map[string]any
		wantRes   *DuplicateBoardRes
		wantErr   string
	}{
		"type: default is structure only": {
			req: dupReq(""), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: structureVars, wantRes: dupRes,
		},
		"type: structure": {
			req: dupReq(DuplicateBoardWithStructure), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: structureVars, wantRes: dupRes,
		},
		"type: pulses": {
			req: dupReq(DuplicateBoardWithPulses), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: dupVars("duplicate_board_with_pulses"), wantRes: dupRes,
		},
		"type: pulses and updates": {
			req: dupReq(DuplicateBoardWithPulsesAndUpdates), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: dupVars("duplicate_board_with_pulses_and_updates"), wantRes: dupRes,
		},
		// Duplicating has no idempotency key, so a 5xx after a committed
		// duplicate would make a second board. Only 429 and complexity errors
		// are retried.
		"no retry: HTTP 503 (duplicate is not idempotent)": {
			req: dupReq(""), replies: []serverReply{httpErr(503)}, wantCalls: 1,
			wantVars: structureVars, wantErr: duplicateBoardErrorPrefix,
		},
		"no retry: GraphQL board not found in 200 response": {
			req: dupReq(""), replies: []serverReply{{status: 200, body: boardNotFoundResp}}, wantCalls: 1,
			wantVars: structureVars, wantErr: "Board not found",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, reqs, err := run(t, tc.req, tc.replies)

			// Make sure retryable errors are retried and everything else is sent once
			require.Len(t, reqs, tc.wantCalls, "unexpected number of requests")
			// Make sure every attempt sends the correct mutation and variables
			for _, r := range reqs {
				require.Equal(t, duplicateBoardMutation, r.Query)
				require.Equal(t, tc.wantVars, r.Variables)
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
