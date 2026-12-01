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

// TestCreateBoardReq_Run verifies CreateBoardReq.Run against a minimal httptest
// server standing in for Monday.com. It asserts the exact mutation and
// variables sent on the wire (including the BoardKind enum type and the
// default kind), that the response is mapped into CreateBoardRes, that a 503 is
// not retried (creates are not idempotent), and that non-retryable GraphQL
// errors (HTTP 200 with an errors array) are surfaced after one request.
// Generic retry behavior is covered in retry_test.go.
func TestCreateBoardReq_Run(t *testing.T) {
	t.Parallel()

	const (
		// The mutation that Run() should be sending
		createBoardMutation = `mutation ($boardKind:BoardKind!$boardName:String!){create_board(board_name: $boardName, board_kind: $boardKind){id,name}}`

		// Response bodies captured from the Monday.com API, except
		// complexityResponse, which is a placeholder. IDs and request IDs were
		// replaced with fake values. successResponse came from a create_board
		// call that also passed a workspace_id, which this mutation does not
		// send; the account got userUnauthorizedResp without one.
		successResponse        = `{"data":{"create_board":{"id":"5555555555","name":"vault-51558 new board"}},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		unauthorizedResponse   = `{"errors":["Not Authenticated"]}`
		userUnauthorizedResp   = `{"errors":[{"message":"User unauthorized to perform action","locations":[{"line":1,"column":39}],"path":["create_board"],"extensions":{"code":"UserUnauthorizedException","status_code":403,"error_data":{}}}],"data":{"create_board":null},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		complexityResponse     = `{"errors":[{"message":"Complexity budget exhausted, retry after 10 seconds"}]}`
		createBoardErrorPrefix = "create_board mutation"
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
	run := func(t *testing.T, req *CreateBoardReq, replies []serverReply) (*CreateBoardRes, []wireRequest, error) {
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

	boardReq := func(kind BoardKind) *CreateBoardReq {
		return &CreateBoardReq{BoardName: "vault-51558 new board", BoardKind: kind, retryDelay: time.Millisecond}
	}
	boardVars := func(kind string) map[string]any {
		return map[string]any{"boardName": "vault-51558 new board", "boardKind": kind}
	}
	publicVars := boardVars("public")
	boardRes := &CreateBoardRes{BoardID: "5555555555", BoardName: "vault-51558 new board"}

	for name, tc := range map[string]struct {
		req       *CreateBoardReq
		replies   []serverReply // the last reply repeats
		wantCalls int
		wantVars  map[string]any
		wantRes   *CreateBoardRes
		wantErr   string
	}{
		"kind: default is public": {
			req: boardReq(""), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: publicVars, wantRes: boardRes,
		},
		"kind: public": {
			req: boardReq(BoardKindPublic), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: publicVars, wantRes: boardRes,
		},
		"kind: private": {
			req: boardReq(BoardKindPrivate), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: boardVars("private"), wantRes: boardRes,
		},
		"kind: share": {
			req: boardReq(BoardKindShare), replies: []serverReply{ok}, wantCalls: 1,
			wantVars: boardVars("share"), wantRes: boardRes,
		},
		"no retry: HTTP 503 (create is not idempotent)": {
			req: boardReq(""), replies: []serverReply{httpErr(503)}, wantCalls: 1,
			wantVars: publicVars, wantErr: createBoardErrorPrefix,
		},
		"no retry: GraphQL user unauthorized in 200 response": {
			req: boardReq(""), replies: []serverReply{{status: 200, body: userUnauthorizedResp}}, wantCalls: 1,
			wantVars: publicVars, wantErr: "User unauthorized to perform action",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, reqs, err := run(t, tc.req, tc.replies)

			// Make sure retryable errors are retried and everything else is sent once
			require.Len(t, reqs, tc.wantCalls, "unexpected number of requests")
			// Make sure every attempt sends the correct mutation and variables
			for _, r := range reqs {
				require.Equal(t, createBoardMutation, r.Query)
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
